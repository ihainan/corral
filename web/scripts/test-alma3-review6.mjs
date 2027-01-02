// Behavioral verification tests for NewAgentDialog findings from Alma batch 3
// (cross-host directory isolation, initialKind preservation, tmux in_session
// pane forwarding, stale cache degradation, Recheck probe precedence, late
// post-logout response guard, multi-session preservation, lockHost scoping,
// and preflight not_found / bad_format blocking).
//
// Loads real TypeScript policy modules AND real React NewAgentDialog component
// with a real hook runner — zero source-code regex assertions.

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

const env = {
  authGeneration: 1,
  storage: new Map(),
  api: async () => ({}),
  createMuxSession: async () => ({}),
  toasts: [],
  react: null,
}

globalThis.__r6 = env
globalThis.__r6ApiError = FakeApiError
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
globalThis.window = {
  setTimeout: (fn, ms) => setTimeout(fn, Math.min(Number(ms) || 0, 5)),
  clearTimeout: (id) => clearTimeout(id),
  addEventListener: () => {},
  removeEventListener: () => {},
  dispatchEvent: () => true,
  matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
}
globalThis.requestAnimationFrame = (fn) => fn()
globalThis.document = { activeElement: null, body: {}, documentElement: {} }

const patchedNewAgent = readSrc('../src/terminal/newAgent.tsx')
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useCallback = (f) => f, useEffect = (...a) => globalThis.__r6.react.useEffect(...a), useMemo = (...a) => globalThis.__r6.react.useMemo(...a), useRef = (...a) => globalThis.__r6.react.useRef(...a), useState = (...a) => globalThis.__r6.react.useState(...a);\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const ArrowLeft=()=>null, Bot=()=>null, Check=()=>null, ChevronDown=()=>null, Copy=()=>null, Download=()=>null, Folder=()=>null, FolderPlus=()=>null, Gauge=()=>null, GitBranch=()=>null, GitFork=()=>null, History=()=>null, Lightbulb=()=>null, Loader2=()=>null, Monitor=()=>null, MoreHorizontal=()=>null, Paperclip=()=>null, Plus=()=>null, RefreshCw=()=>null, RotateCw=()=>null, Search=()=>null, Shield=()=>null, Square=()=>null, X=()=>null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__r6.api(...a), ApiError = globalThis.__r6ApiError, authGen = () => globalThis.__r6.authGeneration, errorText = (e) => e?.message || String(e);\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = (...a) => globalThis.__r6.createMuxSession(...a);\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const effortName = (e) => e, formatShortDate = (ms) => String(ms), t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = (p) => React.createElement("div", { "data-confirm": true, ...p }), copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", ...p }, p.children), isCoarse = () => false, Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {})), MenuLayer = () => null, useToast = () => (m) => globalThis.__r6.toasts.push(m);\n',
  )
  .replace(/^import \{ CorralMascot[^}]*\} from '\.\.\/components\/CorralMascot'\r?\n/m, 'const CorralMascot = () => null;\n')
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p });\n')
  .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m, 'const inferModelProvider = () => null, resolveModelProvider = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__r6Local, storageUser = () => 1;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const isDark = () => false, usePrefs = () => ({ composerEnter: "send" });\n')
  .replace(/^import \{ AgentGlyph, ModelGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null, ModelGlyph = () => null;\n')
  .replace(/^import \{ NewAgentHarnessModelPicker[^}]*\} from '\.\/NewAgentHarnessModelPicker'\r?\n/m, 'const NewAgentHarnessModelPicker = (p) => React.createElement("button", { id: "new-agent-model-select", "data-hm-picker": true, ...p }, p.closedModelText ?? null);\n')
  .replace(/^import \{ SafeMarkdown \} from '\.\/markdown'\r?\n/m, 'const SafeMarkdown = (p) => React.createElement("div", null, p.text);\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{[^}]+\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, MuxIcon = () => null, SessionOptionRow = () => null;\n')
  .replace(/^import \{ sessionOptionLabel(?:,\s*sessionOptionParts)? \} from '\.\/sessionName'\r?\n/m, 'const sessionOptionParts = (s) => { const mux = s.persistence === "tmux" || s.persistence === "herdr" ? s.persistence : undefined; const host = s.host_name || ""; const name = s.display_name || s.mux_session || ""; return { mux, host, name, fullText: [host, name, mux].filter(Boolean).join(" · ") }; }; const sessionOptionLabel = (s) => sessionOptionParts(s).fullText;\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const { hostMuxAvailability, resolveHostNewMuxOptions } = globalThis.__r6OpenPickerLogic;\n')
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
  .replace(/^import \{[^}]+\} from '\.\/worktreeCache'\r?\n/m, 'const fetchHostWorktrees = async () => null, getCachedWorktreeForDir = () => null, getWorktreeCacheVersion = () => 0, peekCachedWorktrees = () => null, recordCreatedWorktree = () => {}, subscribeWorktreeCache = () => () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeLogic'\r?\n/m, 'const computeScopeDirs = (dir) => [dir];\n')
  .replace(
    /^import \{[^}]*\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, agyAcpReasonI18nKey, agyCorraldSetupActionForReason, agyCorraldSetupCtaI18nKey, buildDiscoveredShellOpenChoice, canForkHistoryKind, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, computeHistoryTimeBounds, decideHistoryEnterAction, dedupeHostDirs, discoveredShellOptionValue, extractRepoBasename, filterAttachableDiscoveredShells, findCrossHostMatchingDirs, findExistingSessionForDiscoveredShell, findMatchingDiscoveredShellForName, formatClaudeModelDisplay, formatDisplayDir, formatHistoryProjectParts, formatShortDir, historyRowKey, isAgentModelCacheStale, isBadFolderFormatError, isDiscoveredShellChoice, isHostAcpEntryEligible, isInteractiveEnterTarget, isPrePaneCreateStage, isPrePaneUnknownNewAgentError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupEffort, isValidStartupModel, localDayKey, matchRunningAgentSession, mergePreflightAgents, modelRefreshErrorKey, newAgentRequestSig, normalizeComparableTmuxSocket, normalizeLaunchDir, normalizeLaunchInfoResponse, openCodeDisplayModelName, openCodeGroupInfo, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveAgyAcpAvailability, resolveClaudeAliasModel, resolveEffortState, resolveHistorySearchRow, resolveHistorySelection, resolveHostAgentKinds, resolveHostOptionDirHint, resolveNewAgentBrowseTarget, resolveNewAgentDraft, resolveNewAgentLaunchParams, resolveNewAgentLaunchStages, shouldAutoFetchAgentModels, shouldPreserveNewAgentKey, splitHighlightSegments, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__r6NewAgentPolicy;\n',
  )
  .replace(/^export \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import type \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const { pickInstallHerdrTarget } = globalThis.__r6AccessHint;\n')
  .replace(/^import \{[^}]+\} from '\.\/sendText'\r?\n/m, 'const MAX_SEND_TEXT = 102400, needsPasteNormalize = () => false, normalizeSendText = (s) => s;\n')
  .replace(/^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m, 'const { resolveInitialAgentSession } = globalThis.__r6PaletteLogic;\n')
  .replace(/^import \{[^}]*\} from '\.\/draftTabPolicy'\r?\n/m, `import { decideDraftComposerEnterAction, getCliDraftCapabilities, hasSubstantialDraftInput, resetHighRiskPermissionOnContextChange, resolveLaunchButtonCopyKey, resolveLaunchIntentRecoveryUi } from '${transpileDataUrl(readSrc('../src/terminal/draftTabPolicy.ts'))}';\n`)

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
  env.toasts.length = 0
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

// P2-2: Opening dialog for Host B while viewing Host A conversation must NOT carry Host A's dir
await test('P2-2: Host-targeted open on Host B (no running mux) creates mux on Host B and never leaks Host A dir', async () => {
  const hostA = {
    id: 1,
    name: 'host-a',
    username: 'alice',
    capabilities: { herdr: 'installed', tmux: 'installed', agents: { claude: 'installed' }, checked_at: nowSec },
  }
  const hostB = {
    id: 2,
    name: 'host-b',
    username: 'alice',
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
  newAgentPolicy.writeRecentDirForHost(globalThis.__r6Local, 2, '/project-b')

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

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sessA],
    currentSessionId: 's1',
    currentDir: '/project-a',
    initialHostId: 2,
    initialHostName: 'host-b',
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()

  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault() {} })
  await flush()
  assert.equal(launchedOn.length, 1, 'should launch 1 agent')
  assert.notEqual(launchedOn[0].url, '/api/sessions/s1/agents', 'must NEVER launch on Host A session s1')
  assert.deepEqual(createdMuxHosts, [2], 'must create mux session on Host B (id 2)')
  assert.equal(launchedOn[0].body.dir, '/project-b', 'must use Host B dir, never Host A currentDir /project-a')
  dlg.unmount()
})

// P2-3: Explicit initialKind Codex must NOT be overwritten to Claude by stale host cache
await test('P2-3: NewAgentDialog preserves initialKind Codex despite stale host cache missing Codex', async () => {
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
  const launchInfoDeferred = deferred()
  const launched = []
  env.api = async (method, url, body) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      return launchInfoDeferred.promise
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      launched.push(body)
      return { workspace: 'w1', pane: 'w1:p2' }
    }
    return {}
  }

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [sess],
    initialHostId: 1,
    initialSessionId: 's1',
    initialDir: '/work',
    initialKind: 'codex',
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()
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

// P2-5: NewAgentDialog passes returned pane for tmux in_session: true so arrival matches %5 not %4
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

// P2-6: No running mux + stale (>5m) missing cache must NOT permanently block launch
await test('P2-6: Stale (>5m) missing host caps without running mux must not block NewAgentDialog launch', async () => {
  const staleAt = nowSec - 600
  const host = {
    id: 3,
    name: 'stale-box',
    capabilities: { tmux: 'installed', herdr: 'missing', agents: { claude: 'installed', codex: 'missing' }, checked_at: staleAt },
  }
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

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [],
    initialKind: 'codex',
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await flush()
  dlg.render()
  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault() {} })
  await flush()
  assert.equal(created, 1, 'submitting Codex with stale cache and no mux must create mux session')
  assert.equal(launchedKind, 'codex', 'must launch codex despite stale (>5m) missing host cap')
  dlg.unmount()
})

// P2-8: Recheck probe in NewAgentDialog overrides stale preflight missing and re-enables Start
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
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [initialHost]
    if (method === 'POST' && url === '/api/hosts/1/probe') {
      probed = true
      return { ok: true, host: probedHost }
    }
    if (method === 'GET' && url.includes('/agent-launch-info')) {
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
  await new Promise((r) => setTimeout(r, 240))
  await flush()
  dlg.render()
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

// P2-9: Late success after sign-out/unmount must NOT write storage or call onDone
await test('P2-9: Late launch response after auth change/unmount writes zero storage keys in NewAgentDialog', async () => {
  const host = { id: 1, name: 'box', capabilities: { tmux: 'installed', agents: { codex: 'installed' }, checked_at: nowSec } }
  const sess = { id: 's1', host_id: 1, host_name: 'box', state: 'running', persistence: 'tmux', mux_session: 'main' }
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

  env.authGeneration++
  dlg.unmount()
  env.storage.clear()

  startDef.resolve({ pane: '%2', in_session: true })
  await subP
  await flush()
  assert.equal(env.storage.size, 0, `NewAgentDialog late start wrote storage after logout: ${JSON.stringify([...env.storage.entries()])}`)
  assert.equal(doneCalled, false, 'NewAgentDialog must not call onDone after logout/unmount')
})

// P3-2: resolveInitialAgentSession preserves current session B on a host with multiple sessions [A, B]
await test('P3-2: resolveInitialAgentSession preserves current session B on multi-session host', async () => {
  const sessA = { id: 's-a', host_id: 1, host_name: 'multi-box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const sessB = { id: 's-b', host_id: 1, host_name: 'multi-box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
  const resolved = paletteLogic.resolveInitialAgentSession({
    herdrs: [sessA, sessB],
    initialHostId: 1,
    currentSessionId: 's-b',
  })
  assert.equal(resolved.sid, 's-b', `resolveInitialAgentSession must keep s-b, got ${resolved.sid}`)
})

// P3-3: lockHost=true strictly restricts existing session list to Host A only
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

// P3-4: Preflight missing dir AND bad_format both disable submit and block POST /agents
await test('P3-4: NewAgentDialog blocks submit on preflight not_found AND on bad_format', async () => {
  const host = { id: 1, name: 'box', capabilities: { herdr: 'installed', agents: { claude: 'installed' }, checked_at: nowSec } }
  const sess = { id: 's1', host_id: 1, host_name: 'box', state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }

  for (const [dirErr, dirVal] of [
    ['not_found', '/missing/folder'],
    ['bad_format', '/' + 'a'.repeat(1100)],
  ]) {
    resetEnv()
    let agentStarts = 0
    env.api = async (method, url) => {
      if (method === 'GET' && url === '/api/hosts') return [host]
      if (method === 'GET' && url.includes('/agent-launch-info')) {
        return { preflight: { dir_ok: false, dir_error: dirErr, backend: 'herdr', backend_ok: true, agents: { claude: 'installed' }, checked_at: nowSec } }
      }
      if (method === 'POST' && url.endsWith('/agents')) {
        agentStarts++
        return { workspace: 'w1', pane: 'w1:p1' }
      }
      return {}
    }
    const dlg = mount(newAgentMod.NewAgentDialog, {
      sessions: [sess],
      initialDir: dirVal,
      onDone: () => {},
      onOpen: () => {},
      onClose: () => {},
    })
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
    assert.equal(submitBtn.props.disabled, true, `Submit must be disabled on preflight dir_error=${dirErr}`)
    const form = findEl(dlg.getTree(), (n) => n.type === 'form')
    await form.props.onSubmit({ preventDefault() {} })
    assert.equal(agentStarts, 0, `${dirErr} must block POST /agents`)
    dlg.unmount()
  }
})

if (failures.length > 0) {
  console.error(`\n${failures.length} review6 frontend checks failed`)
  process.exit(1)
}
console.log('\nall review6 frontend behavioral checks passed')
