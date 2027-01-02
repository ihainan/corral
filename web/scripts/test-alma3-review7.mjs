// Behavioral verification tests for NewAgentDialog, connect.tsx createMuxSession,
// and preflight blocking / recovery (adapted from Alma Batch 3 Round 7).
// Loads REAL newAgent.tsx, connect.tsx, OpenPicker.tsx rememberChoice,
// newAgentPolicy.ts, paletteLogic.ts, openPickerLogic.ts — zero source-code regex assertions.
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
  storage: storageMap,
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

const newAgentPolicyMod = await import(transpileDataUrl(readSrc('../src/terminal/newAgentPolicy.ts')))
const sideStateUrl = transpileDataUrl(readSrc('../src/terminal/sideState.ts'))
const paletteLogicMod = await import(
  transpileDataUrl(readSrc('../src/paletteLogic.ts').replace(/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`)),
)
const openPickerLogicMod = await import(transpileDataUrl(readSrc('../src/terminal/openPickerLogic.ts')))
const accessHintMod = await import(transpileDataUrl(readSrc('../src/terminal/accessHint.ts')))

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

// Compile real NewAgentDialog (newAgent.tsx)
const patchedNewAgent = readSrc('../src/terminal/newAgent.tsx')
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useCallback = (f) => f, useEffect = (...a) => globalThis.__r7.react.useEffect(...a), useMemo = (...a) => globalThis.__r7.react.useMemo(...a), useRef = (...a) => globalThis.__r7.react.useRef(...a), useState = (...a) => globalThis.__r7.react.useState(...a);\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const ArrowLeft=()=>null, Bot=()=>null, Check=()=>null, ChevronDown=()=>null, Copy=()=>null, Download=()=>null, Folder=()=>null, FolderPlus=()=>null, Gauge=()=>null, GitBranch=()=>null, GitFork=()=>null, History=()=>null, Lightbulb=()=>null, Loader2=()=>null, Monitor=()=>null, MoreHorizontal=()=>null, Paperclip=()=>null, Plus=()=>null, RefreshCw=()=>null, RotateCw=()=>null, Search=()=>null, Shield=()=>null, Square=()=>null, X=()=>null;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__r7.api(...a), ApiError = globalThis.__r7ApiError, authGen = () => globalThis.__r7.authGeneration, errorText = (e) => e?.message || String(e);\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = (...a) => globalThis.__r7.createMuxSession(...a);\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const effortName = (e) => e, formatShortDate = (ms) => String(ms), t = (k, p) => p ? `${k}:${JSON.stringify(p)}` : k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = (p) => React.createElement("div", { "data-confirm": true, ...p }), copyText = async () => true, Dialog = (p) => React.createElement("div", { role: "dialog", ...p }, p.children), isCoarse = () => false, Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {})), MenuLayer = () => null, useToast = () => (m) => globalThis.__r7.toasts.push(m);\n',
  )
  .replace(/^import \{ CorralMascot[^}]*\} from '\.\.\/components\/CorralMascot'\r?\n/m, 'const CorralMascot = () => null;\n')
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p });\n')
  .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m, 'const inferModelProvider = () => null, resolveModelProvider = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = globalThis.__r7Local, storageUser = () => 1;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const isDark = () => false, usePrefs = () => ({ composerEnter: "send" });\n')
  .replace(/^import \{ AgentGlyph, ModelGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null, ModelGlyph = () => null;\n')
  .replace(/^import \{ NewAgentHarnessModelPicker[^}]*\} from '\.\/NewAgentHarnessModelPicker'\r?\n/m, 'const NewAgentHarnessModelPicker = (p) => React.createElement("button", { id: "new-agent-model-select", "data-hm-picker": true, ...p }, p.closedModelText ?? null);\n')
  .replace(/^import \{ SafeMarkdown \} from '\.\/markdown'\r?\n/m, 'const SafeMarkdown = (p) => React.createElement("div", null, p.text);\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{[^}]+\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, MuxIcon = () => null, SessionOptionRow = () => null;\n')
  .replace(/^import \{ sessionOptionLabel(?:,\s*sessionOptionParts)? \} from '\.\/sessionName'\r?\n/m, 'const sessionOptionParts = (s) => { const mux = s.persistence === "tmux" || s.persistence === "herdr" ? s.persistence : undefined; const host = s.host_name || ""; const name = s.display_name || s.mux_session || ""; return { mux, host, name, fullText: [host, name, mux].filter(Boolean).join(" · ") }; }; const sessionOptionLabel = (s) => sessionOptionParts(s).fullText;\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const { hostMuxAvailability, resolveHostNewMuxOptions } = globalThis.__r7OpenPickerLogic;\n')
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
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, agyAcpReasonI18nKey, agyCorraldSetupActionForReason, agyCorraldSetupCtaI18nKey, buildDiscoveredShellOpenChoice, canForkHistoryKind, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, computeHistoryTimeBounds, decideHistoryEnterAction, dedupeHostDirs, discoveredShellOptionValue, extractRepoBasename, filterAttachableDiscoveredShells, findCrossHostMatchingDirs, findExistingSessionForDiscoveredShell, findMatchingDiscoveredShellForName, formatClaudeModelDisplay, formatDisplayDir, formatHistoryProjectParts, formatShortDir, historyRowKey, isAgentModelCacheStale, isBadFolderFormatError, isDiscoveredShellChoice, isHostAcpEntryEligible, isInteractiveEnterTarget, isPrePaneCreateStage, isPrePaneUnknownNewAgentError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupEffort, isValidStartupModel, localDayKey, matchRunningAgentSession, mergePreflightAgents, modelRefreshErrorKey, newAgentRequestSig, normalizeComparableTmuxSocket, normalizeLaunchDir, normalizeLaunchInfoResponse, openCodeDisplayModelName, openCodeGroupInfo, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveAgyAcpAvailability, resolveClaudeAliasModel, resolveEffortState, resolveHistorySearchRow, resolveHistorySelection, resolveHostAgentKinds, resolveHostOptionDirHint, resolveNewAgentBrowseTarget, resolveNewAgentDraft, resolveNewAgentLaunchParams, resolveNewAgentLaunchStages, shouldAutoFetchAgentModels, shouldPreserveNewAgentKey, splitHighlightSegments, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__r7NewAgentPolicy;\n',
  )
  .replace(/^export \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import type \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const { pickInstallHerdrTarget } = globalThis.__r7AccessHint;\n')
  .replace(/^import \{[^}]+\} from '\.\/sendText'\r?\n/m, 'const MAX_SEND_TEXT = 102400, needsPasteNormalize = () => false, normalizeSendText = (s) => s;\n')
  .replace(/^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m, 'const { resolveInitialAgentSession } = globalThis.__r7PaletteLogic;\n')
  .replace(/^import \{[^}]*\} from '\.\/draftTabPolicy'\r?\n/m, `import { decideDraftComposerEnterAction, getCliDraftCapabilities, hasSubstantialDraftInput, resetHighRiskPermissionOnContextChange, resolveLaunchButtonCopyKey, resolveLaunchIntentRecoveryUi } from '${transpileDataUrl(readSrc('../src/terminal/draftTabPolicy.ts'))}';\n`)

const newAgentMod = await import(transpileDataUrl(patchedNewAgent, true))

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
  env.toasts.length = 0
  env.api = async () => {
    throw new Error('api stub not configured')
  }
  env.createMuxSession = async () => {
    throw new Error('createMuxSession stub not configured')
  }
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

// 1. P2-3 (regression): No running mux -> initialKind Codex preserved over default Claude
await test('P2-3: NewAgentDialog with no running mux preserves initialKind Codex over default Claude', async () => {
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
    if (method === 'POST' && url === '/api/launch-intents') return { intent_id: body?.intent_id ?? 'li_test', status: 'in_progress' }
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
  await flush()
  dlg.render()

  resolveHosts([host])
  await flush()
  dlg.render()

  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  assert.ok(form, 'form rendered')
  await form.props.onSubmit({ preventDefault: () => {} })
  await flush()
  assert.equal(agentCalls.length, 1, 'submitted once')
  assert.equal(agentCalls[0].body.kind, 'codex', `expected initialKind codex, got ${agentCalls[0].body.kind}`)
  dlg.unmount()
})

// 2. P3 (recheck window): Recheck confirms claude missing & codex installed ->
//    BEFORE forced preflight returns, Submit MUST stay disabled (cannot submit claude)
await test('P3 (recheck window): Submit stays disabled for missing Claude after Recheck before refreshed preflight returns', async () => {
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
    if (method === 'POST' && url === '/api/launch-intents') return { intent_id: body?.intent_id ?? 'li_test', status: 'in_progress' }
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

  const recheckBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && textOf(n).includes('newAgent.recheck'))
  assert.ok(recheckBtn, 'recheck button rendered when all CLIs missing')
  await recheckBtn.props.onClick()
  await flush()
  dlg.render()

  const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.ok(submitBtn, 'submit button present')
  assert.equal(submitBtn.props.disabled, true, 'Submit button MUST be disabled when selected kind (claude) is confirmed missing by fresh probe')

  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault: () => {} })
  await flush()
  assert.equal(agentCalls.length, 0, `must NOT submit missing claude during recheck window (got ${JSON.stringify(agentCalls)})`)

  const codexRadio = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'radio' && textOf(n).includes('newAgent.kind.codex'))
  assert.ok(codexRadio, 'Codex radio chip visible after probe')
  codexRadio.props.onClick()
  dlg.render()
  const submitBtn2 = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submitBtn2.props.disabled, false, 'Submit enabled after user selects installed Codex')
  const form2 = findEl(dlg.getTree(), (n) => n.type === 'form')
  const submitP = form2.props.onSubmit({ preventDefault: () => {} })
  await flush()
  dlg.render()
  // While the refreshed preflight is still in flight, start waits (showing busy) before sending POST.
  const waitingBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(waitingBtn.props['aria-busy'], true, 'Submit button must show busy while waiting for refreshed preflight')
  assert.equal(agentCalls.length, 0, 'must wait for refreshed preflight before sending POST')
  resolveRefreshPreflight?.({
    preflight: { dir_ok: true, backend_ok: true, agents: { claude: 'missing', codex: 'installed' }, checked_at: nowSec + 11 },
    models: {},
  })
  await submitP
  await flush(24)
  assert.equal(agentCalls.length, 1)
  assert.equal(agentCalls[0].body.kind, 'codex')
  dlg.unmount()
})

// 3. P3 (late mux creation after logout): createMuxSession must NOT call rememberChoice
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

  const p1 = connectMod.createMuxSession({ hostId: 1, kind: 'tmux_new', name: 'dev' })
  await flush()
  env.authGeneration++
  env.storage.clear()
  resolvePost({ id: 'sess-late', host_id: 1, host_name: 'box', persistence: 'tmux', mux_session: 'dev', state: 'running' })
  await p1
  assert.equal(
    env.storage.get('corral.lastOpen.1'),
    undefined,
    `createMuxSession wrote corral.lastOpen.1 after logout: ${env.storage.get('corral.lastOpen.1')}`,
  )

  env.storage.clear()
  const p2 = connectMod.createMuxSession({ hostId: 2, kind: 'tmux_new', name: 'work' })
  await flush()
  resolvePost({ id: 'sess-ok', host_id: 2, host_name: 'box2', persistence: 'tmux', mux_session: 'work', state: 'running' })
  await p2
  assert.ok(env.storage.get('corral.lastOpen.2'), 'normal createMuxSession still writes corral.lastOpen.2')
})

// 4. P3-4: Preflight missing dir blocks submit in NewAgentDialog and re-enables when user edits dir
await test('P3-4: Preflight missing dir blocks submit and re-enables once user changes dir', async () => {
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
  let agentPosts = 0
  env.api = async (method, url) => {
    if (method === 'GET' && url === '/api/hosts') return [host]
    if (method === 'GET' && url.includes('/agent-launch-info')) {
      const missing = url.includes('gone')
      return {
        preflight: { dir_ok: !missing, dir_error: missing ? 'not_found' : undefined, backend_ok: true, agents: { claude: 'installed' } },
        models: {},
      }
    }
    if (method === 'GET' && url.includes('/agent-models')) {
      return { models: [], source: 'none', can_refresh: false }
    }
    if (method === 'POST' && url.endsWith('/agents')) {
      agentPosts++
      return { pane: '%1', in_session: true }
    }
    throw new Error(`unexpected api ${method} ${url}`)
  }

  const dlg = mount(newAgentMod.NewAgentDialog, {
    sessions: [existingSess],
    currentSessionId: 'sess-dir',
    currentDir: '/gone/dir',
    onDone: () => {},
    onOpen: () => {},
    onClose: () => {},
  })
  await sleep(220)
  await flush()
  dlg.render()

  const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submitBtn.props.disabled, true, 'Submit MUST be disabled when preflight reports dir_ok=false')

  const form = findEl(dlg.getTree(), (n) => n.type === 'form')
  await form.props.onSubmit({ preventDefault: () => {} })
  await flush()
  assert.equal(agentPosts, 0, 'must NOT post /agents when dir is missing')

  const dirInput = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input')
  assert.ok(dirInput, 'dir input present')
  dirInput.props.onChange({ target: { value: '/valid/dir' } })
  dlg.render()
  await sleep(220)
  await flush()
  dlg.render()
  const submitBtnEdited = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
  assert.equal(submitBtnEdited.props.disabled, false, 'Submit re-enables once user changes dir to valid folder')
  dlg.unmount()
})

if (failures > 0) {
  console.error(`\n${failures} review7 checks failed`)
  process.exit(1)
}
console.log('\nall review7 behavioral checks passed')
