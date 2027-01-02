import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const policySrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgentPolicy.ts', import.meta.url)), 'utf8')
const policyOut = ts.transpileModule(policySrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const policy = await import(`data:text/javascript;base64,${Buffer.from(policyOut).toString('base64')}`)

// 1. Pure policy tests: auto-fetch eligibility, error key mapping, flight dedup.
assert.equal(policy.shouldAutoFetchAgentModels('opencode'), true)
assert.equal(policy.shouldAutoFetchAgentModels('agy'), true)
assert.equal(policy.shouldAutoFetchAgentModels('codex'), true)
assert.equal(policy.shouldAutoFetchAgentModels('devin'), true)
assert.equal(policy.shouldAutoFetchAgentModels('claude'), false)

// 1b. Real model name checklist -> unified modelMark icon family recognition.
{
  const iconsPath = fileURLToPath(new URL('../src/terminal/agentIcons.tsx', import.meta.url))
  const assetsDir = fileURLToPath(new URL('../src/assets/llm-providers/', import.meta.url))
  const iconsSrc = readFileSync(iconsPath, 'utf8')
    .replace(/^import \{ useId, useMemo \} from 'react'\r?\n/m, 'const useId = () => "id", useMemo = (fn) => fn();\n')
    .replace(/^import \{ Cpu, SquareTerminal \} from 'lucide-react'\r?\n/m, 'const Cpu = () => null, SquareTerminal = () => null;\n')
    .replace(
      /^import (\w+) from '\.\.\/assets\/llm-providers\/([^']+?)\?raw'\r?\n/gm,
      (_all, name, file) => `const ${name} = ${JSON.stringify(readFileSync(assetsDir + file, 'utf8'))};\n`,
    )
  const iconsOut = ts.transpileModule(iconsSrc, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  }).outputText
  const iconsMod = await import(`data:text/javascript;base64,${Buffer.from(iconsOut).toString('base64')}`)
  const claudeRaw = readFileSync(assetsDir + 'claude-color.svg', 'utf8')
  const anthropicRaw = readFileSync(assetsDir + 'anthropic.svg', 'utf8')

  const realModelChecklist = [
    // Claude series (must use Claude starburst icon, NOT Anthropic logo)
    ['Claude Opus 5.5', undefined, 'claude'],
    ['claude-sonnet-4-6', undefined, 'claude'],
    ['sonnet', undefined, 'claude'],
    ['haiku', undefined, 'claude'],
    ['opus[1m]', undefined, 'claude'],
    ['Claude Fable 5.2', undefined, 'claude'],
    ['opencode-go/claude-opus-4-6', undefined, 'claude'],
    // OpenAI / GPT / Codex / o-series
    ['GPT-6.3-Astra', undefined, 'openai'],
    ['gpt-5.3-codex', undefined, 'openai'],
    ['codex', undefined, 'openai'],
    ['o3-mini', undefined, 'openai'],
    ['o4-mini', undefined, 'openai'],
    ['o1-pro', undefined, 'openai'],
    ['opencode-go/gpt-5.4', undefined, 'openai'],
    // Gemini / Gemma
    ['Gemini 4 Neon', undefined, 'gemini'],
    ['gemini-2.5-pro', undefined, 'gemini'],
    ['gemma-3-27b', undefined, 'gemini'],
    ['opencode-go/gemini-4-argon', undefined, 'gemini'],
    // DeepSeek
    ['deepseek-v3.2', undefined, 'deepseek'],
    ['opencode-go/deepseek-r1', undefined, 'deepseek'],
    // Kimi / Moonshot
    ['opencode-go/kimi-k2.5', undefined, 'kimi'],
    ['moonshot-v1-128k', undefined, 'kimi'],
    // GLM / Zhipu
    ['GLM-5.3', undefined, 'zhipu'],
    ['opencode-go/glm-5.3', undefined, 'zhipu'],
    ['zhipu-glm-4.7', undefined, 'zhipu'],
    // Qwen
    ['qwen3-coder-plus', undefined, 'qwen'],
    ['opencode-go/qwen3-max', undefined, 'qwen'],
    // Grok
    ['Grok 4.7', undefined, 'grok'],
    ['opencode-go/grok-code-fast-1', undefined, 'grok'],
    // Hunyuan (hy3, hy4-flash, hunyuan)
    ['hy3', undefined, 'hunyuan'],
    ['hy4-flash', undefined, 'hunyuan'],
    ['opencode-go/hy4-flash', undefined, 'hunyuan'],
    ['hunyuan-turbos', undefined, 'hunyuan'],
    // LongCat
    ['longcat-flash-chat', undefined, 'longcat'],
    ['opencode-go/longcat-flash', undefined, 'longcat'],
    // MiniMax
    ['MiniMax-M2.5', undefined, 'minimax'],
    ['opencode-go/minimax-m2.5', undefined, 'minimax'],
    // Xiaomi MiMo
    ['mimo-v2-pro', undefined, 'mimo'],
    ['opencode-go/mimo-v2-flash', undefined, 'mimo'],
    // StepFun
    ['step-3.5-flash', undefined, 'step'],
    ['opencode-go/step-3.5-flash', undefined, 'step'],
    // Meta (Muse)
    ['muse-spark', undefined, 'meta'],
    ['opencode-go/muse-1', undefined, 'meta'],
    // NVIDIA (Nemotron)
    ['nemotron-3-super', undefined, 'nvidia'],
    ['opencode-go/nemotron-ultra-253b', undefined, 'nvidia'],
    // Mistral
    ['mistral-large-2512', undefined, 'mistral'],
    ['opencode-go/devstral-small', undefined, 'mistral'],
    // Doubao / Seed
    ['doubao-seed-2.0-pro', undefined, 'doubao'],
    ['opencode-go/seed-1.6-thinking', undefined, 'doubao'],
    // Devin (SWE / Adaptive / Fusion)
    ['SWE-2.1', undefined, 'devin'],
    ['Adaptive', undefined, 'devin'],
    ['fusion-1', undefined, 'devin'],
    // Cohere
    ['cohere-command-a', undefined, 'cohere'],
    // Unrecognized -> undefined (falls back to neutral Cpu icon)
    ['beam', undefined, undefined],
    ['iceman', undefined, undefined],
    ['flint', undefined, undefined],
    ['big-pickle', undefined, undefined],
    ['opencode-go/big-pickle', undefined, undefined],
    // Word-boundary & prefix isolation checks
    ['hybrid-test', undefined, undefined],
    ['python-coder', undefined, undefined],
    ['anthropic/big-pickle', undefined, undefined],
    ['openai/beam', undefined, undefined],
    // Default label falls back to desc
    ['Default', 'Opus 5.5 · Most capable', 'claude'],
  ]

  for (const [model, desc, wantId] of realModelChecklist) {
    const got = iconsMod.modelMark(model, desc)
    assert.equal(got?.id, wantId, `modelMark(${JSON.stringify(model)}, ${JSON.stringify(desc)}) = ${got?.id}, want ${wantId}`)
  }

  // Assert Claude series renders Claude's starburst icon (#D97757), NOT Anthropic's logo.
  for (const m of ['Claude Opus 5.5', 'sonnet', 'haiku', 'Claude Fable 5.2', 'opencode-go/claude-sonnet-4-6']) {
    const mark = iconsMod.modelMark(m)
    assert.equal(mark?.id, 'claude')
    assert.equal(mark?.rawSvg, claudeRaw, `${m} must use claude-color.svg`)
    assert.notEqual(mark?.rawSvg, anthropicRaw, `${m} must not use anthropic.svg`)
  }
}

assert.equal(policy.modelRefreshErrorKey('opencode', 'command_not_found'), 'newAgent.modelRefreshCommandNotFound')
assert.equal(policy.modelRefreshErrorKey('agy', 'timeout'), 'newAgent.modelRefreshTimeout')
assert.equal(policy.modelRefreshErrorKey('agy', 'ssh_channels_busy'), 'newAgent.modelRefreshBusy')
assert.equal(policy.modelRefreshErrorKey('opencode', 'empty'), 'newAgent.modelRefreshEmpty')
assert.equal(policy.modelRefreshErrorKey('opencode', 'parse_failed'), 'newAgent.modelRefreshParseFailed')
assert.equal(policy.modelRefreshErrorKey('opencode', 'exec_failed'), 'newAgent.modelRefreshCommandFailed')
assert.equal(policy.modelRefreshErrorKey('codex', 'not_found'), 'newAgent.modelRefreshNotFound')
assert.equal(policy.modelRefreshErrorKey('devin', 'permission_denied'), 'newAgent.modelRefreshPermission')

{
  const tracker = new policy.AgentModelFlightTracker()
  let calls = 0
  let resolveFirst
  const p1 = tracker.run('h:1:opencode', () => {
    calls++
    return new Promise((resolve) => {
      resolveFirst = resolve
    })
  })
  const p2 = tracker.run('h:1:opencode', () => {
    calls++
    return Promise.resolve('second')
  })
  assert.equal(calls, 1, 'same key while in-flight must share single promise')
  assert.equal(p1, p2)
  assert.equal(tracker.has('h:1:opencode'), true)
  resolveFirst('first')
  assert.equal(await p1, 'first')
  assert.equal(await p2, 'first')
  assert.equal(tracker.has('h:1:opencode'), false, 'settled flight must clean up')
}

// 2. Behavioral component tests for NewAgentDialog model auto-fetch, manual refresh,
//    deduplication, stale-response protection (switch kind & close), and error notices.
class FakeApiError extends Error {
  constructor(code, message) {
    super(message || code)
    this.code = code
  }
}

const newAgentTsx = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const patchedNewAgent = newAgentTsx
  .replace(
    /^import \{[^}]+\} from 'react'\r?\n/m,
    'const useCallback = (f) => f, useEffect = (...a) => globalThis.__namReact.useEffect(...a), useMemo = (...a) => globalThis.__namReact.useMemo(...a), useRef = (...a) => globalThis.__namReact.useRef(...a), useState = (...a) => globalThis.__namReact.useState(...a);\n',
  )
  .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const ArrowLeft = () => null, Bot = () => null, Check = () => null, ChevronDown = () => null, Copy = () => null, Download = () => null, Folder = () => null, FolderPlus = () => null, Gauge = () => null, GitBranch = () => null, GitFork = () => null, History = () => null, Lightbulb = () => null, Loader2 = () => null, Monitor = () => null, MoreHorizontal = () => null, Paperclip = () => null, Plus = () => null, RefreshCw = () => null, RotateCw = () => null, Search = () => null, Shield = () => null, Square = () => null, X = () => null;\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__namApi(...a), ApiError = globalThis.__namApiError, authGen = () => 0, errorText = (e) => String(e);\n',
  )
  .replace(/^import \{ createMuxSession \} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = async () => ({});\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const effortName = (e) => e ? e[0].toUpperCase() + e.slice(1) : "", formatShortDate = (ms) => String(ms), t = (k, p) => p ? `${k}(${Object.values(p).join(",")})` : k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = () => null, copyText = async () => true, Dialog = ({ children }) => React.createElement("div", { role: "dialog" }, children), isCoarse = () => false, Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {})), MenuLayer = () => null, useToast = () => () => {};\n',
  )
  .replace(/^import \{ CorralMascot[^}]*\} from '\.\.\/components\/CorralMascot'\r?\n/m, 'const CorralMascot = () => null;\n')
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p }, p.triggerContent ?? null);\n')
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = { get: (k) => (globalThis.__namLocal?.get(k) ?? null), set: (k, v) => { globalThis.__namLocal?.set(k, v) } }, storageUser = () => 1;\n')
  .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const isDark = () => false, usePrefs = () => ({ composerEnter: "send" });\n')
  .replace(/^import \{ AgentGlyph, ModelGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null, ModelGlyph = ({ model, desc }) => React.createElement("span", { "data-model-glyph": model || desc || "fallback" });\n')
  .replace(/^import \{ NewAgentHarnessModelPicker[^}]*\} from '\.\/NewAgentHarnessModelPicker'\r?\n/m, 'const NewAgentHarnessModelPicker = (p) => React.createElement("button", { id: "new-agent-model-select", "data-hm-picker": true, ...p }, p.closedModelText ?? null);\n')
  .replace(/^import \{ SafeMarkdown \} from '\.\/markdown'\r?\n/m, 'const SafeMarkdown = () => null;\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{[^}]*SessionOptionRow[^}]*\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, MuxIcon = () => null, SessionOptionRow = ({ session, hostOnly }) => React.createElement("span", null, [session.host_name, !hostOnly && (session.display_name || session.mux_session), session.persistence].filter(Boolean).join(" · "));\n')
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
  .replace(/^import \{[^}]+\} from '\.\/worktreeCache'\r?\n/m, 'const fetchHostWorktrees = async () => null, getCachedWorktreeForDir = () => null, getWorktreeCacheVersion = () => 0, peekCachedWorktrees = () => null, recordCreatedWorktree = () => {}, subscribeWorktreeCache = () => () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeLogic'\r?\n/m, 'const computeScopeDirs = (d) => [d];\n')
  .replace(
    /^import \{[^}]*\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, agyAcpReasonI18nKey, agyCorraldSetupActionForReason, agyCorraldSetupCtaI18nKey, buildDiscoveredShellOpenChoice, canForkHistoryKind, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, computeHistoryTimeBounds, decideHistoryEnterAction, dedupeHostDirs, discoveredShellOptionValue, extractRepoBasename, filterAttachableDiscoveredShells, findCrossHostMatchingDirs, findExistingSessionForDiscoveredShell, findMatchingDiscoveredShellForName, formatClaudeModelDisplay, formatDisplayDir, formatHistoryProjectParts, formatShortDir, historyRowKey, isAgentModelCacheStale, isBadFolderFormatError, isDiscoveredShellChoice, isHostAcpEntryEligible, isInteractiveEnterTarget, isPrePaneCreateStage, isPrePaneUnknownNewAgentError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupEffort, isValidStartupModel, localDayKey, matchRunningAgentSession, mergePreflightAgents, modelRefreshErrorKey, newAgentRequestSig, normalizeComparableTmuxSocket, normalizeLaunchDir, normalizeLaunchInfoResponse, openCodeDisplayModelName, openCodeGroupInfo, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveAgyAcpAvailability, resolveClaudeAliasModel, resolveEffortState, resolveHistorySearchRow, resolveHistorySelection, resolveHostAgentKinds, resolveHostOptionDirHint, resolveNewAgentBrowseTarget, resolveNewAgentDraft, resolveNewAgentLaunchParams, resolveNewAgentLaunchStages, shouldAutoFetchAgentModels, shouldPreserveNewAgentKey, splitHighlightSegments, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__namPolicy;\n',
  )
  .replace(/^export \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import type \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const pickInstallHerdrTarget = (list) => list.find((h) => h.capabilities?.herdr !== "installed") ?? null;\n')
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

globalThis.__namApiError = FakeApiError
globalThis.__namPolicy = policy
globalThis.React = {
  createElement: (type, props, ...children) => {
    const flat = children.flat()
    if (typeof type === 'function') {
      return type({ ...(props ?? {}), children: flat })
    }
    return { type, props: props ?? {}, children: flat }
  },
  Fragment: Symbol('Fragment'),
}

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

function deferred() {
  let resolve, reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

async function flush() {
  for (let i = 0; i < 8; i++) {
    await Promise.resolve()
  }
}

function mountDialog(props, apiHandler) {
  const slots = []
  let cursor = 0
  let pendingEffects = []
  let tree = null
  let unmounted = false
  const sameDeps = (a, b) => a && b && a.length === b.length && a.every((v, i) => Object.is(v, b[i]))

  globalThis.__namApi = apiHandler
  globalThis.__namReact = {
    useState: (init) => {
      const i = cursor++
      if (!slots[i]) slots[i] = { kind: 'state', value: typeof init === 'function' ? init() : init }
      const set = (next) => {
        if (unmounted) {
          // Track any illegal post-unmount state updates during test assertions.
          unmountedWrites.push(i)
          return
        }
        slots[i].value = typeof next === 'function' ? next(slots[i].value) : next
      }
      return [slots[i].value, set]
    },
    useRef: (init) => {
      const i = cursor++
      if (!slots[i]) slots[i] = { kind: 'ref', value: { current: init } }
      return slots[i].value
    },
    useMemo: (fn, deps) => {
      const i = cursor++
      const prev = slots[i]
      if (!prev || !sameDeps(prev.deps, deps)) {
        slots[i] = { kind: 'memo', deps, value: fn() }
      }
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

  const unmountedWrites = []
  const render = () => {
    cursor = 0
    pendingEffects = []
    tree = NewAgentDialog(props)
    const effects = pendingEffects
    pendingEffects = []
    for (const eff of effects) {
      if (typeof eff.cleanup === 'function') eff.cleanup()
      const cleanup = eff.fn()
      slots[eff.i].cleanup = typeof cleanup === 'function' ? cleanup : undefined
    }
    return tree
  }

  const unmount = () => {
    unmounted = true
    for (const s of slots) {
      if (s?.kind === 'effect' && typeof s.cleanup === 'function') s.cleanup()
    }
  }

  const getTree = () => tree
  const selectKind = (k) => {
    const btn = findEl(tree, (n) => n.type === 'button' && n.props?.role === 'radio' && n.props?.title === `newAgent.kind.${k}`)
    assert.ok(btn, `kind radio button ${k} not found`)
    btn.props.onClick()
    render()
  }
  const modelListbox = () => findEl(tree, (n) => n.props?.['data-listbox'] === true && n.props?.id === 'new-agent-model-select')
  const effortListbox = () => findEl(tree, (n) => n.props?.['data-listbox'] === true && n.props?.id === 'new-agent-effort-select')
  const modelTrigger = () => modelListbox()
  const refreshBtn = () => findEl(tree, (n) => n.type === 'button' && n.props?.className === 'new-agent-model-refresh')
  const modelMenuItems = () => {
    const lb = modelListbox()
    assert.ok(lb, 'model listbox not found')
    return (lb.props.options ?? []).map((o) => ({ value: o.value, label: o.text, group: o.group, groupKey: o.groupKey, searchText: o.searchText }))
  }
  const statusNotice = () => {
    const p = findEl(tree, (n) => n.type === 'p' && n.props?.role === 'status')
    if (!p) return ''
    const span = findEl(p, (n) => n.type === 'span')
    return span ? textOf(span) : textOf(p)
  }

  render()
  return { render, unmount, getTree, selectKind, modelListbox, effortListbox, modelTrigger, refreshBtn, modelMenuItems, statusNotice, unmountedWrites }
}

const makeSess = (hostId) => ({
  id: `sess-${hostId}`,
  host_id: hostId,
  host_name: `box-${hostId}`,
  state: 'running',
  persistence: 'herdr',
  meta: { t: 'herdr', workspaces: [] },
})

const makeProps = (hostId) => ({
  sessions: [makeSess(hostId)],
  onDone: () => {},
  onOpen: () => {},
  onClose: () => {},
})

// Case A: Cold OpenCode auto-fetches once, shows 「正在获取…」 during flight, populates list on success,
//         and manual Refresh updates the list.
{
  const calls = []
  const dAuto = deferred()
  const dManual = deferred()
  let refreshCount = 0
  const dlg = mountDialog(makeProps(201), async (_m, path) => {
    calls.push(path)
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) return { models: [{ value: 'opus', label: 'Opus', provider: 'anthropic' }], source: 'fallback', can_refresh: false }
    if (path.endsWith('kind=opencode')) return { models: [], source: 'none', can_refresh: true }
    if (path.endsWith('kind=opencode&refresh=1')) {
      refreshCount++
      return refreshCount === 1 ? dAuto.promise : dManual.promise
    }
    return { models: [], source: 'none', can_refresh: false }
  })
  await flush()
  dlg.render()

  dlg.selectKind('opencode')
  await flush()
  dlg.render()

  assert.equal(refreshCount, 1, 'cold opencode must auto-fetch once without clicking refresh')
  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelFetching', 'dropdown trigger must show fetching state')
  assert.ok(dlg.refreshBtn()?.props?.disabled, 'refresh button must be disabled while fetching')

  dAuto.resolve({
    models: [{ value: 'opencode-go/deepseek-v4-pro', label: 'opencode-go/deepseek-v4-pro', provider: 'deepseek' }],
    source: 'detected',
    can_refresh: true,
    refreshed: true,
  })
  await flush()
  dlg.render()

  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelDefault')
  assert.equal(dlg.statusNotice(), '')
  assert.equal(dlg.effortListbox(), null, 'OpenCode must hide effort picker')
  const ocOpt = dlg.modelMenuItems().find((it) => it.value === 'opencode-go/deepseek-v4-pro')
  assert.ok(ocOpt, 'auto-fetched model must appear in dropdown menu immediately')
  assert.equal(ocOpt.label, 'deepseek-v4-pro', 'OpenCode row displays model name without prefix')
  assert.equal(ocOpt.group, 'OpenCode Go', 'OpenCode groups by prefix')
  assert.ok(ocOpt.searchText.includes('opencode-go'), 'OpenCode search matches prefix')
  assert.ok(dlg.refreshBtn() && !dlg.refreshBtn().props.disabled, 'refresh button enabled after fetch')

  // Manual refresh triggers a second refresh=1 and immediately displays updated list.
  dlg.refreshBtn().props.onClick()
  dlg.render()
  assert.equal(refreshCount, 2)
  assert.ok(dlg.refreshBtn().props.disabled)
  dManual.resolve({
    models: [{ value: 'anthropic/claude-opus-5-5', label: 'anthropic/claude-opus-5-5', provider: 'anthropic' }],
    source: 'detected',
    can_refresh: true,
    refreshed: true,
  })
  await flush()
  dlg.render()
  assert.ok(
    dlg.modelMenuItems().some((it) => it.value === 'anthropic/claude-opus-5-5' && it.label === 'claude-opus-5-5'),
    'manually refreshed model must replace previous list immediately',
  )
  dlg.unmount()
}

// Case B: Failure hints (command_not_found, timeout, other error) fall back to default / manual input.
for (const [hostId, kind, refreshError, wantKey] of [
  [202, 'agy', 'command_not_found', 'newAgent.modelRefreshCommandNotFound'],
  [203, 'opencode', 'timeout', 'newAgent.modelRefreshTimeout'],
  [204, 'agy', 'exec_failed', 'newAgent.modelRefreshCommandFailed'],
]) {
  const dlg = mountDialog(makeProps(hostId), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) return { models: [], source: 'fallback', can_refresh: false }
    if (path.endsWith(`kind=${kind}`)) return { models: [], source: 'none', can_refresh: true }
    if (path.endsWith(`kind=${kind}&refresh=1`)) {
      return { models: [], source: 'none', can_refresh: true, refreshed: false, refresh_error: refreshError }
    }
    return { models: [], source: 'none', can_refresh: false }
  })
  await flush()
  dlg.render()
  dlg.selectKind(kind)
  await flush()
  dlg.render()

  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelDefault', `${kind}/${refreshError} falls back to default`)
  assert.equal(dlg.statusNotice(), wantKey, `${kind}/${refreshError} shows expected notice key`)
  const labels = dlg.modelMenuItems().map((it) => it.label)
  assert.deepEqual(labels, ['newAgent.modelDefault', 'newAgent.modelCustom'], 'falls back to default + manual input')
  dlg.unmount()
}

// Case C: Stale response does NOT overwrite current display after switching kind, AND
//         switching back while still in-flight deduplicates without firing a second request.
{
  const dAgy = deferred()
  let agyRefreshCalls = 0
  const dlg = mountDialog(makeProps(205), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) {
      return { models: [{ value: 'sonnet', label: 'Sonnet', provider: 'anthropic' }], source: 'fallback', can_refresh: false }
    }
    if (path.endsWith('kind=agy')) return { models: [], source: 'none', can_refresh: true }
    if (path.endsWith('kind=agy&refresh=1')) {
      agyRefreshCalls++
      return dAgy.promise
    }
    return { models: [], source: 'none', can_refresh: false }
  })
  await flush()
  dlg.render()

  // Start agy auto-fetch.
  dlg.selectKind('agy')
  await flush()
  dlg.render()
  assert.equal(agyRefreshCalls, 1)
  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelFetching')

  // Switch away to claude, then switch back to agy while agy refresh is still in-flight -> deduped!
  dlg.selectKind('claude')
  await flush()
  dlg.render()
  dlg.selectKind('agy')
  await flush()
  dlg.render()
  assert.equal(agyRefreshCalls, 1, 're-selecting same kind while in-flight must NOT start a second fetch')
  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelFetching')

  // Switch to claude again BEFORE agy settles.
  dlg.selectKind('claude')
  await flush()
  dlg.render()

  // Now agy resolves with an error + models: must NOT overwrite claude's models or notice!
  dAgy.resolve({
    models: [{ value: 'gemini-4-neon-high', label: 'Gemini 4 Neon (High)', provider: 'gemini' }],
    source: 'detected',
    can_refresh: true,
    refreshed: false,
    refresh_error: 'timeout',
  })
  await flush()
  dlg.render()

  assert.equal(dlg.statusNotice(), '', 'stale agy error must not overwrite claude notice')
  const claudeLabels = dlg.modelMenuItems().map((it) => it.label)
  assert.ok(claudeLabels.includes('Sonnet'), 'claude models must remain intact')
  assert.ok(!claudeLabels.includes('Gemini 4 Neon (High)'), 'stale agy model must not leak into claude')
  dlg.unmount()
}

// Case D: Closing/unmounting dialog while auto-fetch is in-flight ignores late response safely.
{
  const dOC = deferred()
  const dlg = mountDialog(makeProps(206), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) return { models: [], source: 'fallback', can_refresh: false }
    if (path.endsWith('kind=opencode')) return { models: [], source: 'none', can_refresh: true }
    if (path.endsWith('kind=opencode&refresh=1')) return dOC.promise
    return { models: [], source: 'none', can_refresh: false }
  })
  await flush()
  dlg.render()
  dlg.selectKind('opencode')
  await flush()
  dlg.render()

  dlg.unmount()
  dOC.resolve({
    models: [{ value: 'opencode-go/deepseek-v4-pro', label: 'opencode-go/deepseek-v4-pro', provider: 'deepseek' }],
    source: 'detected',
    can_refresh: true,
    refreshed: true,
  })
  await flush()
  assert.deepEqual(dlg.unmountedWrites, [], 'late response after dialog close must not call setState')
}

// Case E: Re-attaching to an in-flight manual refresh after switching kind and switching back:
//         when the in-flight request fails with a network error, restore cached models via cache-only GET
//         without triggering a new remote refresh.
{
  const dManual = deferred()
  let ocCacheCalls = 0
  let ocRefreshCalls = 0
  const cachedResp = {
    models: [{ value: 'opencode-go/deepseek-v4-pro', label: 'opencode-go/deepseek-v4-pro', provider: 'deepseek' }],
    source: 'detected',
    can_refresh: true,
  }
  const dlg = mountDialog(makeProps(207), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) {
      return { models: [{ value: 'opus', label: 'Opus', provider: 'anthropic' }], source: 'fallback', can_refresh: false }
    }
    if (path.endsWith('kind=opencode')) {
      ocCacheCalls++
      return cachedResp
    }
    if (path.endsWith('kind=opencode&refresh=1')) {
      ocRefreshCalls++
      return dManual.promise
    }
    return { models: [], source: 'none', can_refresh: false }
  })
  await flush()
  dlg.render()

  dlg.selectKind('opencode')
  await flush()
  dlg.render()
  assert.equal(ocCacheCalls, 1)
  assert.equal(ocRefreshCalls, 0)
  assert.ok(dlg.modelMenuItems().some((it) => it.value === 'opencode-go/deepseek-v4-pro'))

  // Start manual refresh, then switch away and back while still in-flight.
  dlg.refreshBtn().props.onClick()
  dlg.render()
  assert.equal(ocRefreshCalls, 1)

  dlg.selectKind('claude')
  await flush()
  dlg.render()
  dlg.selectKind('opencode')
  await flush()
  dlg.render()
  assert.equal(ocRefreshCalls, 1, 're-attaching in-flight refresh must not trigger second refresh=1')

  // In-flight refresh fails with a network error -> notice shown AND cached list restored via cache GET.
  dManual.reject(new FakeApiError('network', 'offline'))
  await flush()
  dlg.render()

  assert.equal(ocRefreshCalls, 1, 'failure recovery must not trigger a new remote refresh=1')
  assert.ok(ocCacheCalls >= 2, 'failure recovery must re-read cached models without refresh=1')
  assert.equal(dlg.statusNotice(), 'newAgent.modelRefreshCommandFailed')
  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelDefault')
  assert.ok(dlg.refreshBtn() && !dlg.refreshBtn().props.disabled, 'refresh button re-enabled after error')
  assert.ok(
    dlg.modelMenuItems().some((it) => it.value === 'opencode-go/deepseek-v4-pro'),
    'cached models must be restored after re-attached refresh network error',
  )
  dlg.unmount()
}

// Case F: Re-attaching to an in-flight manual refresh after closing and reopening the dialog:
//         timeout failure restores cached models via cache-only GET without starting a new remote refresh.
{
  const dManual = deferred()
  let agyCacheCalls = 0
  let agyRefreshCalls = 0
  const cachedResp = {
    models: [{ value: 'gemini-4-neon-high', label: 'Gemini 4 Neon (High)', provider: 'gemini' }],
    source: 'detected',
    can_refresh: true,
  }
  const apiHandler = async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) return { models: [], source: 'fallback', can_refresh: false }
    if (path.endsWith('kind=agy')) {
      agyCacheCalls++
      return cachedResp
    }
    if (path.endsWith('kind=agy&refresh=1')) {
      agyRefreshCalls++
      return dManual.promise
    }
    return { models: [], source: 'none', can_refresh: false }
  }

  const dlg1 = mountDialog(makeProps(208), apiHandler)
  await flush()
  dlg1.render()
  dlg1.selectKind('agy')
  await flush()
  dlg1.render()
  assert.equal(agyCacheCalls, 1)
  dlg1.refreshBtn().props.onClick()
  dlg1.render()
  assert.equal(agyRefreshCalls, 1)

  // Close and reopen dialog while refresh is still in-flight.
  dlg1.unmount()
  const dlg2 = mountDialog(makeProps(208), apiHandler)
  await flush()
  dlg2.render()
  dlg2.selectKind('agy')
  await flush()
  dlg2.render()
  assert.equal(agyRefreshCalls, 1, 'reopened dialog must join existing in-flight refresh')

  dManual.reject(new FakeApiError('timeout', 'request timed out'))
  await flush()
  dlg2.render()

  assert.equal(agyRefreshCalls, 1, 'timeout recovery must not trigger a new remote refresh=1')
  assert.ok(agyCacheCalls >= 2, 'timeout recovery must re-read cached models without refresh=1')
  assert.equal(dlg2.statusNotice(), 'newAgent.modelRefreshTimeout')
  assert.ok(
    dlg2.modelMenuItems().some((it) => it.label === 'Gemini 4 Neon (High)'),
    'reopened dialog must restore cached models after in-flight timeout',
  )
  assert.deepEqual(dlg1.unmountedWrites, [], 'closed dialog must never receive state updates')
  dlg2.unmount()
}

// Case G: Cold Codex (source: 'none') and fallback Devin (source: 'fallback') both auto-fetch once;
//         Devin keeps fallback options visible during refresh and on failure with a retryable notice.
{
  const dCodex = deferred()
  const dDevin = deferred()
  let codexRefreshes = 0
  let devinRefreshes = 0
  const dlg = mountDialog(makeProps(209), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) return { models: [], source: 'fallback', can_refresh: false }
    if (path.endsWith('kind=codex')) return { models: [], source: 'none', can_refresh: true }
    if (path.endsWith('kind=codex&refresh=1')) {
      codexRefreshes++
      return dCodex.promise
    }
    if (path.endsWith('kind=devin')) {
      return {
        models: [
          { value: 'swe', label: 'SWE' },
          { value: 'opus', label: 'Opus' },
        ],
        source: 'fallback',
        can_refresh: true,
      }
    }
    if (path.endsWith('kind=devin&refresh=1')) {
      devinRefreshes++
      return dDevin.promise
    }
    return { models: [], source: 'none', can_refresh: false }
  })
  await flush()
  dlg.render()

  // Codex cold auto-fetch.
  dlg.selectKind('codex')
  await flush()
  dlg.render()
  assert.equal(codexRefreshes, 1, 'cold codex must auto-fetch once')
  dCodex.resolve({
    models: [
      {
        value: 'gpt-6.3-astra',
        label: 'GPT-6.3-Astra',
        default_effort: 'medium',
        efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'ultra', value: 'ultra' }],
      },
    ],
    source: 'detected',
    can_refresh: true,
    refreshed: true,
  })
  await flush()
  dlg.render()
  assert.ok(dlg.modelMenuItems().some((it) => it.value === 'gpt-6.3-astra'))

  // Devin fallback auto-fetch keeps fallback items visible and retains them on failure.
  dlg.selectKind('devin')
  await flush()
  dlg.render()
  assert.equal(devinRefreshes, 1, 'fallback devin must auto-fetch once')
  assert.ok(dlg.modelMenuItems().some((it) => it.value === 'swe'), 'fallback devin models must stay visible during background refresh')
  assert.notEqual(textOf(dlg.modelTrigger()), 'newAgent.modelFetching', 'fallback devin must not flicker to fetching text')
  dDevin.resolve({ models: [], source: 'fallback', can_refresh: true, refreshed: false, refresh_error: 'not_found' })
  await flush()
  dlg.render()
  assert.ok(dlg.modelMenuItems().some((it) => it.value === 'swe'), 'fallback devin models must be retained on refresh failure')
  assert.equal(dlg.statusNotice(), 'newAgent.modelRefreshNotFound')
  dlg.unmount()
}

// Case H: Stale (>12h) cached models display immediately without flicker, refresh in background once,
//         and NEVER overwrite the user's chosen model or effort!
{
  const dStale = deferred()
  let staleRefreshes = 0
  const dlg = mountDialog(makeProps(210), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) return { models: [], source: 'fallback', can_refresh: false }
    if (path.endsWith('kind=codex')) {
      return {
        models: [
          {
            value: 'gpt-6.2-sol',
            label: 'GPT-6.2-Sol',
            default_effort: 'medium',
            efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }],
          },
        ],
        source: 'detected',
        can_refresh: true,
        stale: true,
        cached_at: Math.floor((Date.now() - 15 * 3600 * 1000) / 1000),
      }
    }
    if (path.endsWith('kind=codex&refresh=1')) {
      staleRefreshes++
      return dStale.promise
    }
    return { models: [], source: 'none', can_refresh: false }
  })
  await flush()
  dlg.render()

  dlg.selectKind('codex')
  await flush()
  dlg.render()
  assert.equal(staleRefreshes, 1, 'stale (>12h) codex cache must trigger background refresh once')
  assert.notEqual(textOf(dlg.modelTrigger()), 'newAgent.modelFetching', 'stale cache must render immediately without fetching flicker')
  assert.ok(dlg.modelMenuItems().some((it) => it.value === 'gpt-6.2-sol'))

  // User picks a model and effort while background refresh is still in-flight.
  dlg.modelListbox().props.onChange('gpt-6.2-sol')
  dlg.render()
  dlg.effortListbox().props.onChange('high')
  dlg.render()
  assert.equal(dlg.modelListbox().props.value, 'gpt-6.2-sol')
  assert.equal(dlg.effortListbox().props.value, 'high')

  // Background refresh settles with an updated list -> user selection MUST stay unchanged!
  dStale.resolve({
    models: [
      {
        value: 'gpt-6.3-astra',
        label: 'GPT-6.3-Astra',
        default_effort: 'medium',
        efforts: [{ level: 'low', value: 'low' }, { level: 'high', value: 'high' }],
      },
      {
        value: 'gpt-6.2-sol',
        label: 'GPT-6.2-Sol',
        default_effort: 'medium',
        efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }],
      },
    ],
    source: 'detected',
    can_refresh: true,
    refreshed: true,
  })
  await flush()
  dlg.render()
  assert.equal(dlg.modelListbox().props.value, 'gpt-6.2-sol', 'background refresh must preserve selected model')
  assert.equal(dlg.effortListbox().props.value, 'high', 'background refresh must preserve selected effort')
  assert.ok(dlg.modelMenuItems().some((it) => it.value === 'gpt-6.3-astra'), 'refreshed models must be merged into list')
  dlg.unmount()
}

// Case I: Model switching preserves effort if supported, resets if unsupported (Opus -> Haiku);
//         switching agent resets both model and effort.
{
  const dlg = mountDialog(makeProps(211), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('kind=claude')) {
      return {
        models: [
          { value: 'opus', label: 'Opus 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'high', value: 'high' }, { level: 'max', value: 'max' }] },
          { value: 'sonnet', label: 'Sonnet 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'high', value: 'high' }] },
          { value: 'haiku', label: 'Haiku 4.5', efforts: [] },
        ],
        source: 'detected',
        can_refresh: false,
      }
    }
    return { models: [], source: 'detected', can_refresh: false }
  })
  await flush()
  dlg.render()

  dlg.modelListbox().props.onChange('opus')
  dlg.render()
  dlg.effortListbox().props.onChange('high')
  dlg.render()
  assert.equal(dlg.effortListbox().props.value, 'high')

  // Opus -> Sonnet: 'high' is supported -> preserved!
  dlg.modelListbox().props.onChange('sonnet')
  dlg.render()
  assert.equal(dlg.effortListbox().props.value, 'high', 'supported effort must be preserved when switching models')

  // Sonnet -> Haiku: no efforts -> reset to '' and disabled!
  dlg.modelListbox().props.onChange('haiku')
  dlg.render()
  assert.equal(dlg.effortListbox().props.value, '', 'unsupported effort must reset when switching to Haiku')
  assert.equal(dlg.effortListbox().props.disabled, true, 'effort box must be disabled for Haiku')

  // Switch back to Opus with 'max', then switch agent -> both reset!
  dlg.modelListbox().props.onChange('opus')
  dlg.render()
  dlg.effortListbox().props.onChange('max')
  dlg.render()
  dlg.selectKind('codex')
  await flush()
  dlg.render()
  assert.equal(dlg.modelListbox().props.value, '', 'switching agent must reset model')
  assert.equal(dlg.effortListbox().props.value, '', 'switching agent must reset effort')
  dlg.unmount()
}

// Case J: Claude alias remapping, env origin labels/tooltips, and picked-model effort defaults.
{
  const dlg = mountDialog(makeProps(212), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('/agent-launch-info')) {
      return {
        models: {
          claude: {
            model: 'gpt-6.3-astra',
            effort: 'high',
            source: 'env',
            model_env: 'ANTHROPIC_DEFAULT_FABLE_MODEL',
            effort_source: 'config',
            top_effort: 'high',
            alias_models: {
              fable: 'gpt-6.3-astra',
              opus: 'claude-sonnet-5-5',
            },
            model_efforts: {
              'claude-opus-5-5': 'low',
            },
          },
        },
        preflight: { dir_ok: true, backend: 'herdr', backend_ok: true, agents: { claude: 'installed' } },
      }
    }
    if (path.includes('kind=claude')) {
      return {
        models: [
          { value: 'fable', label: 'Fable', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'max', value: 'max' }] },
          { value: 'opus', label: 'Opus 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'max', value: 'max' }] },
          { value: 'sonnet', label: 'Sonnet 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }] },
          { value: 'haiku', label: 'Haiku 4.5', efforts: [] },
        ],
        source: 'detected',
        can_refresh: false,
      }
    }
    return { models: [], source: 'detected', can_refresh: false }
  })
  // Trigger debounced agent-launch-info fetch (180ms debounce).
  await new Promise((r) => setTimeout(r, 260))
  await flush()
  dlg.render()

  const modelBox = dlg.modelListbox()
  const effBox = dlg.effortListbox()
  // Default row shows actual model (gpt-6.3-astra) + env origin + tooltip with ANTHROPIC_DEFAULT_FABLE_MODEL.
  const defOpt = modelBox.props.options[0]
  assert.ok(defOpt.text.includes('gpt-6.3-astra'), `default option must show actual model, got ${defOpt.text}`)
  assert.ok(defOpt.text.includes('newAgent.fromEnvVar'), `default option must show env origin, got ${defOpt.text}`)
  assert.ok(defOpt.title.includes('ANTHROPIC_DEFAULT_FABLE_MODEL'), `default option tooltip must include env var name, got ${defOpt.title}`)
  assert.ok(modelBox.props.title.includes('ANTHROPIC_DEFAULT_FABLE_MODEL'), `model trigger title must include env var name, got ${modelBox.props.title}`)

  // Fable option shows mapped actual model + actual model glyph; unmapped Sonnet has no runs note.
  const fableOpt = modelBox.props.options.find((o) => o.value === 'fable')
  assert.ok(fableOpt.text.includes('newAgent.modelRunsActual'), `mapped fable option must include runs note, got ${fableOpt.text}`)
  assert.ok(fableOpt.title.includes('gpt-6.3-astra') && fableOpt.title.includes('ANTHROPIC_DEFAULT_FABLE_MODEL'))
  const fableGlyph = findEl(fableOpt.render, (n) => n.props?.['data-model-glyph'] !== undefined)
  assert.equal(fableGlyph?.props?.['data-model-glyph'], 'gpt-6.3-astra', 'mapped fable option must use actual model icon')

  const sonnetOpt = modelBox.props.options.find((o) => o.value === 'sonnet')
  assert.equal(sonnetOpt.text, 'Sonnet 5.5', 'unmapped sonnet option must remain unchanged')

  // Selecting mapped Fable updates trigger to show actual model icon + runs note, and effort defaults to top-level high.
  modelBox.props.onChange('fable')
  dlg.render()
  const modelBoxAfterFable = dlg.modelListbox()
  const triggerGlyph = findEl(modelBoxAfterFable.props.triggerContent, (n) => n.props?.['data-model-glyph'] !== undefined)
  assert.equal(triggerGlyph?.props?.['data-model-glyph'], 'gpt-6.3-astra', 'collapsed trigger must use actual model icon')
  assert.ok(textOf(modelBoxAfterFable.props.triggerContent).includes('newAgent.modelRunsActual'), 'collapsed trigger must show mapped actual model')
  const effAfterFable = dlg.effortListbox()
  assert.ok(effAfterFable.props.options[0].text.includes('High') && effAfterFable.props.options[0].text.includes('newAgent.fromHostConfig'))

  // Selecting Opus (mapped to claude-sonnet-5-5 -> Rule 4 medium, model default!)
  modelBoxAfterFable.props.onChange('opus')
  dlg.render()
  const effAfterOpus = dlg.effortListbox()
  assert.ok(effAfterOpus.props.options[0].text.includes('Medium') && effAfterOpus.props.options[0].text.includes('newAgent.effortModelDefault'))

  // Selecting unmapped Sonnet (claude-sonnet-5-5 -> Rule 4 medium, model default!)
  dlg.modelListbox().props.onChange('sonnet')
  dlg.render()
  const effAfterSonnet = dlg.effortListbox()
  assert.ok(effAfterSonnet.props.options[0].text.includes('Medium') && effAfterSonnet.props.options[0].text.includes('newAgent.effortModelDefault'))
  dlg.unmount()
}

// Case K: Shared Claude effort rule table (same JSON file tested by Go/Python).
{
  const sharedPath = fileURLToPath(new URL('../../internal/web/testdata/claude_effort_cases.json', import.meta.url))
  const cases = JSON.parse(readFileSync(sharedPath, 'utf8'))
  assert.ok(Array.isArray(cases) && cases.length >= 20, 'shared Claude effort table must have >= 20 cases')
  for (const c of cases) {
    const isUnsetEnv = c.env_effort === 'auto' || c.env_effort === 'unset'
    const hostInfo = {
      ...(c.env_effort && !isUnsetEnv ? { effort: c.env_effort, effort_env: 'CLAUDE_CODE_EFFORT_LEVEL', effort_source: 'env' } : {}),
      ...(isUnsetEnv ? { effort_env: 'CLAUDE_CODE_EFFORT_LEVEL', effort_unset: true } : {}),
      ...(c.model_efforts ? { model_efforts: c.model_efforts } : {}),
      ...(c.project_effort ? { project_effort: c.project_effort } : {}),
      ...(c.user_effort ? { top_effort: c.user_effort } : {}),
      ...(c.max_effort ? { max_effort: c.max_effort } : {}),
      ...(c.alias_models ? { alias_models: c.alias_models } : {}),
      ...(c.alias_targets ? { alias_targets: c.alias_targets } : {}),
    }
    const got = policy.resolveClaudeEffortForModel(c.model, hostInfo)
    const wantEffort = c.want_effort || undefined
    const wantOrigin = c.want_origin === 'config' ? 'host' : (c.want_origin || undefined)
    assert.equal(got.effort, wantEffort, `shared case ${c.name}: effort mismatch`)
    assert.equal(got.origin, wantOrigin, `shared case ${c.name}: origin mismatch`)
  }
}

// Case L: Part A UI labels for agent default ("Claude Code default" / "Codex default"),
// OpenCode "last used", unmatched custom name, fallback "Follow host config", and
// verifying the first row passes NO model argument on launch.
{
  const dlg = mountDialog(makeProps(213), async (_m, path) => {
    if (path === '/api/hosts') return []
    if (path.includes('/agent-launch-info')) {
      return {
        models: {
          claude: {
            model: 'claude-opus-5-5',
            effort: 'high',
            source: 'default',
            effort_source: 'config',
            top_effort: 'high',
            model_efforts: { 'claude-opus-5-5': 'high' },
          },
          codex: {
            model: 'gpt-6.3-astra',
            effort: 'medium',
            source: 'default',
            effort_source: 'model',
          },
          opencode: {
            model: 'anthropic/custom-unlisted-model',
            effort: 'high',
            source: 'recent',
            effort_source: 'recent',
          },
        },
        preflight: {
          dir_ok: true,
          backend: 'herdr',
          backend_ok: true,
          agents: { claude: 'installed', codex: 'installed', opencode: 'installed', agy: 'installed' },
        },
      }
    }
    if (path.includes('kind=claude')) {
      return {
        models: [
          { value: 'opus', label: 'Opus 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'xhigh', value: 'xhigh' }, { level: 'max', value: 'max' }] },
        ],
        source: 'detected',
        can_refresh: false,
      }
    }
    return { models: [], source: 'detected', can_refresh: false }
  })
  await new Promise((r) => setTimeout(r, 260))
  await flush()
  dlg.render()

  // Claude Code: shows Opus 5.5 + "Claude Code default", effort High + "From host config", never bare Follow host config.
  const claudeModel = dlg.modelListbox()
  const claudeEff = dlg.effortListbox()
  assert.equal(claudeModel.props.value, '')
  assert.ok(claudeModel.props.options[0].text.includes('Opus 5.5'), `claude default opt: ${claudeModel.props.options[0].text}`)
  assert.ok(claudeModel.props.options[0].text.includes('newAgent.fromAgentDefault(newAgent.kind.claude)'), `claude origin: ${claudeModel.props.options[0].text}`)
  assert.ok(!claudeModel.props.options[0].text.includes('newAgent.modelDefault'), 'must not show bare Follow host config when model is known')
  assert.ok(textOf(claudeModel.props.triggerContent).includes('Opus 5.5'))
  assert.ok(textOf(claudeModel.props.triggerContent).includes('newAgent.fromAgentDefault(newAgent.kind.claude)'))
  assert.ok(textOf(claudeEff.props.triggerContent).includes('High'))
  assert.ok(textOf(claudeEff.props.triggerContent).includes('newAgent.fromHostConfig'))
  // Launching with first row selected passes NO model or effort argument.
  const claudeParams = policy.resolveNewAgentLaunchParams({
    kind: 'claude',
    modelChoice: claudeModel.props.value,
    customModel: '',
    effortChoice: claudeEff.props.value,
    isCustom: false,
    cachedModels: [],
    hostModelRaw: 'claude-opus-5-5',
  })
  assert.deepEqual(claudeParams, { model: '', effort: '' })

  // Codex: shows gpt-6.3-astra + "Codex default", effort Medium + "Model default".
  dlg.selectKind('codex')
  await flush()
  dlg.render()
  const codexModel = dlg.modelListbox()
  const codexEff = dlg.effortListbox()
  assert.ok(codexModel.props.options[0].text.includes('gpt-6.3-astra'))
  assert.ok(codexModel.props.options[0].text.includes('newAgent.fromAgentDefault(newAgent.kind.codex)'))
  assert.ok(textOf(codexEff.props.triggerContent).includes('Medium'))
  assert.ok(textOf(codexEff.props.triggerContent).includes('newAgent.effortModelDefault'))

  // OpenCode: unmatched model still shown by name + "Last used".
  dlg.selectKind('opencode')
  await flush()
  dlg.render()
  const ocModel = dlg.modelListbox()
  assert.ok(ocModel.props.options[0].text.includes('anthropic/custom-unlisted-model'))
  assert.ok(ocModel.props.options[0].text.includes('newAgent.fromLastUsed'))

  // Antigravity: no model in launchInfo -> falls back to "Follow host config".
  dlg.selectKind('agy')
  await flush()
  dlg.render()
  const agyModel = dlg.modelListbox()
  assert.equal(agyModel.props.options[0].text, 'newAgent.modelDefault')
  dlg.unmount()
}

// Case M: Round 2 Findings 1, 2, 2b, 3, 4 on mounted NewAgentDialog
{
  const nowSec = Math.floor(Date.now() / 1000)
  const staleAt = nowSec - 600
  const checkedKindOf = (dlg) => {
    const radio = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'radio' && n.props?.['aria-checked'] === true)
    return radio?.props?.title?.replace('newAgent.kind.', '') ?? ''
  }
  const visibleKindsOf = (dlg) => {
    const out = []
    const walk = (n) => {
      if (!n || typeof n !== 'object') return
      if (Array.isArray(n)) return n.forEach(walk)
      if (n.type === 'button' && n.props?.role === 'radio' && typeof n.props?.title === 'string' && n.props.title.startsWith('newAgent.kind.')) {
        out.push(n.props.title.replace('newAgent.kind.', ''))
      }
      if (n.props?.children) walk(n.props.children)
      if (n.children) walk(n.children)
    }
    walk(dlg.getTree())
    return out
  }
  const setDirOf = (dlg, nextDir) => {
    const inp = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input')
    assert.ok(inp, 'dir input not found')
    inp.props.onChange({ target: { value: nextDir } })
    dlg.render()
  }

  // Finding 1: changing folder after live preflight switches Claude->Codex must NOT snap back to stale cached Claude or wipe model/effort
  {
    const hostCached = {
      id: 301,
      name: 'box-301',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec - 10,
      },
    }
    let liCalls = 0
    const dSecond = deferred()
    const dlg = mountDialog({ ...makeProps(301), initialHosts: [hostCached] }, async (_m, path) => {
      if (path === '/api/hosts') return [hostCached]
      if (path.includes('/agent-launch-info')) {
        liCalls++
        if (liCalls === 1) {
          return {
            preflight: {
              dir_ok: true,
              backend_ok: true,
              agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
              checked_at: nowSec,
            },
            inferred_from_config: true,
          }
        }
        return dSecond.promise
      }
      if (path.includes('kind=codex')) {
        return {
          models: [{ value: 'gpt-6.3-astra', label: 'GPT-6.3-Astra', efforts: [{ level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }] }],
          source: 'detected',
          can_refresh: false,
        }
      }
      return { models: [], source: 'fallback', can_refresh: false }
    })
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex', 'Finding 1: live preflight switched missing Claude to Codex')
    await flush()
    dlg.render()
    dlg.modelListbox().props.onChange('gpt-6.3-astra')
    dlg.render()
    dlg.effortListbox().props.onChange('high')
    dlg.render()
    assert.equal(dlg.modelListbox().props.value, 'gpt-6.3-astra')
    assert.equal(dlg.effortListbox().props.value, 'high')

    // Change folder -> starts second launch-info; must NEVER go back to cached Claude or clear model/effort
    setDirOf(dlg, '~/other-project')
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex', 'Finding 1: changing dir must keep Codex while preflight #2 is pending')
    assert.deepEqual(visibleKindsOf(dlg), ['codex'], 'Finding 1: changing dir must keep live host agents, not stale cache')
    assert.equal(dlg.modelListbox().props.value, 'gpt-6.3-astra', 'Finding 1: model choice must survive dir change')
    assert.equal(dlg.effortListbox().props.value, 'high', 'Finding 1: effort choice must survive dir change')

    await new Promise((r) => setTimeout(r, 240))
    dSecond.resolve({
      preflight: {
        dir_ok: true,
        backend_ok: true,
        agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec + 1,
      },
      inferred_from_config: true,
    })
    await flush()
    dlg.render()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex')
    assert.equal(dlg.modelListbox().props.value, 'gpt-6.3-astra', 'Finding 1: model choice must survive preflight #2')
    assert.equal(dlg.effortListbox().props.value, 'high', 'Finding 1: effort choice must survive preflight #2')
    dlg.unmount()
  }

  // Finding 2: failed preflight (HTTP 500) must NOT switch Codex back to uninstalled last-used Claude or drop chosen model
  {
    globalThis.__namLocal = new Map([['corral.newAgentKindByHost', JSON.stringify({ '302': 'claude' })]])
    const hostStale = {
      id: 302,
      name: 'box-302',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: staleAt,
      },
    }
    const dlg = mountDialog({ ...makeProps(302), initialHosts: [hostStale] }, async (_m, path) => {
      if (path === '/api/hosts') return [hostStale]
      if (path.includes('/agent-launch-info')) throw new Error('HTTP 500')
      if (path.includes('kind=codex')) {
        return {
          models: [{ value: 'gpt-6.3-astra', label: 'GPT-6.3-Astra', efforts: [{ level: 'high', value: 'high' }] }],
          source: 'detected',
          can_refresh: false,
        }
      }
      return { models: [], source: 'fallback', can_refresh: false }
    })
    await flush()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex', 'Finding 2: opens on Codex when stale cache says Claude missing')
    dlg.modelListbox().props.onChange('gpt-6.3-astra')
    dlg.render()
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    dlg.render()
    assert.equal(visibleKindsOf(dlg).length, 5, 'Finding 2: failed preflight reopens expired missing agents')
    assert.equal(checkedKindOf(dlg), 'codex', 'Finding 2: failed preflight must NOT switch Codex back to uninstalled Claude')
    assert.equal(dlg.modelListbox().props.value, 'gpt-6.3-astra', 'Finding 2: chosen Codex model must NOT be cleared')
    dlg.unmount()

    // Also test Finding 2 WITHOUT picking a model on Codex: failed preflight still must NOT flip Codex -> Claude
    const dlg2 = mountDialog({ ...makeProps(302), initialHosts: [hostStale] }, async (_m, path) => {
      if (path === '/api/hosts') return [hostStale]
      if (path.includes('/agent-launch-info')) throw new Error('HTTP 500')
      return { models: [], source: 'fallback', can_refresh: false }
    })
    await flush()
    dlg2.render()
    assert.equal(checkedKindOf(dlg2), 'codex')
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg2.render()
    dlg2.render()
    assert.equal(visibleKindsOf(dlg2).length, 5)
    assert.equal(checkedKindOf(dlg2), 'codex', 'Finding 2: even without picking model, failed preflight must keep Codex')
    dlg2.unmount()
    globalThis.__namLocal = undefined
  }

  // Finding 2b: choosing model/effort on auto-selected kind counts as picking that kind by hand
  {
    const hostBoth = {
      id: 303,
      name: 'box-303',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: staleAt,
      },
    }
    const dLi = deferred()
    const dlg = mountDialog({ ...makeProps(303), initialHosts: [hostBoth] }, async (_m, path) => {
      if (path === '/api/hosts') return [hostBoth]
      if (path.includes('/agent-launch-info')) return dLi.promise
      if (path.includes('kind=claude')) {
        return {
          models: [{ value: 'sonnet', label: 'Sonnet 5.5', efforts: [{ level: 'high', value: 'high' }] }],
          source: 'detected',
          can_refresh: false,
        }
      }
      return { models: [], source: 'fallback', can_refresh: false }
    })
    await flush()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'claude')
    dlg.modelListbox().props.onChange('sonnet')
    dlg.render()
    await new Promise((r) => setTimeout(r, 240))
    dLi.resolve({
      preflight: {
        dir_ok: true,
        backend_ok: true,
        agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec,
      },
      inferred_from_config: true,
    })
    await flush()
    dlg.render()
    dlg.render()
    // Once the live check confirms claude is missing and only codex is shown, the
    // selected kind must always be one shown for the current host (codex), never an
    // invisible missing kind leaving all cards unchecked and submit disabled.
    assert.equal(checkedKindOf(dlg), 'codex', 'Finding 2b / Round 3-3: once check confirms claude missing, selected kind must be shown codex')
    dlg.unmount()
  }

  // Finding 3: empty/null/malformed /agent-launch-info response (HTTP 204 or empty 200) must act as failed check
  for (const [hid, badPayload] of [[304, null], [305, {}]]) {
    const hostAllMissing = {
      id: hid,
      name: `box-${hid}`,
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'missing', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: staleAt,
      },
    }
    const dlg = mountDialog({ ...makeProps(hid), initialHosts: [hostAllMissing] }, async (_m, path) => {
      if (path === '/api/hosts') return [hostAllMissing]
      if (path.includes('/agent-launch-info')) return badPayload
      return { models: [], source: 'fallback', can_refresh: false }
    })
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    assert.equal(visibleKindsOf(dlg).length, 5, `Finding 3 (${JSON.stringify(badPayload)}): stale all-missing must reopen all 5 agents`)
    dlg.unmount()
  }

  // Finding 4: Devin without model must NOT render a visible <p id="new-agent-effort-hint" className="hint">;
  // instead show concise text inside disabled effort trigger and keep sr-only description for screen readers.
  // (Antigravity now supports standalone --effort and keeps effort enabled.)
  {
    const hostDevin = {
      id: 306,
      name: 'box-306',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'missing', codex: 'missing', devin: 'installed', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec - 10,
      },
    }
    const dlg = mountDialog({ ...makeProps(306), initialHosts: [hostDevin] }, async (_m, path) => {
      if (path === '/api/hosts') return [hostDevin]
      if (path.includes('/agent-launch-info')) {
        return {
          models: {},
          preflight: {
            dir_ok: true,
            backend_ok: true,
            agents: hostDevin.capabilities.agents,
            checked_at: nowSec,
          },
          inferred_from_config: true,
        }
      }
      return { models: [], source: 'detected', can_refresh: false }
    })
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    const visibleHintP = findEl(dlg.getTree(), (n) => n.type === 'p' && n.props?.id === 'new-agent-effort-hint')
    assert.equal(visibleHintP, null, 'Finding 4: must NOT render visible <p id="new-agent-effort-hint"> under form')
    const effLb = dlg.effortListbox()
    assert.ok(effLb && effLb.props.disabled, 'Finding 4: effort control must be disabled')
    assert.equal(textOf(effLb.props.triggerContent), 'newAgent.effortPickModelFirst', 'Finding 4: disabled trigger shows pick-model-first text')
    assert.equal(effLb.props.describedBy, 'new-agent-effort-hint', 'Finding 4: keeps aria-describedby for screen readers')
    const srHint = findEl(dlg.getTree(), (n) => n.type === 'span' && n.props?.id === 'new-agent-effort-hint' && n.props?.className === 'sr-only')
    assert.ok(srHint && textOf(srHint) === 'newAgent.effortNeedsModel', 'Finding 4: sr-only description carries full reason')
    dlg.unmount()
  }
}

// ============================================================================
// Case N: Round 3 review2.md Findings 1, 2, 3, 7 mounted in NewAgentDialog
// ============================================================================
{
  const checkedKindOf = (dlg) => {
    const btn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'radio' && n.props['aria-checked'] === true)
    return btn?.props?.title ? btn.props.title.replace('newAgent.kind.', '').split(' ')[0] : null
  }
  const visibleKindsOf = (dlg) => {
    const out = []
    const walk = (n) => {
      if (!n || typeof n !== 'object') return
      if (Array.isArray(n)) return n.forEach(walk)
      if (n.type === 'button' && n.props?.role === 'radio' && typeof n.props?.title === 'string' && n.props.title.startsWith('newAgent.kind.')) {
        out.push(n.props.title.replace('newAgent.kind.', ''))
      }
      if (n.props?.children) walk(n.props.children)
      if (n.children) walk(n.children)
    }
    walk(dlg.getTree())
    return out
  }
  const clickKindOf = (dlg, k) => {
    const btn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.role === 'radio' && n.props?.title?.split(' ')[0] === `newAgent.kind.${k}`)
    assert.ok(btn, `expected radio button for ${k}`)
    btn.props.onClick()
  }
  const setDirOf = (dlg, nextDir) => {
    const inp = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.id === 'new-agent-dir-input')
    assert.ok(inp, 'expected dir input')
    inp.props.onChange({ target: { value: nextDir } })
    dlg.render()
  }
  const selectSessionOf = (dlg, nextSid) => {
    const lb = findEl(dlg.getTree(), (n) => n.props?.id === 'new-agent-session-select' && typeof n.props?.onChange === 'function')
    assert.ok(lb, 'expected session listbox')
    lb.props.onChange(nextSid)
  }

  // Finding 1: out-of-order /agent-launch-info response #1 arriving AFTER #2 must be
  // dropped before updating host capabilities or launchInfo (even if #3 then fails).
  {
    const nowSec = Math.floor(Date.now() / 1000)
    const hostCodex = {
      id: 401,
      name: 'box-401',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec - 10,
      },
    }
    const d1 = deferred()
    const d2 = deferred()
    let liCalls = 0
    const dlg = mountDialog({ ...makeProps(401), initialHosts: [hostCodex] }, async (_m, path) => {
      if (path === '/api/hosts') return [hostCodex]
      if (path.includes('/agent-launch-info')) {
        liCalls++
        if (liCalls === 1) return d1.promise
        if (liCalls === 2) return d2.promise
        throw new Error('HTTP 500')
      }
      return { models: [], source: 'fallback', can_refresh: false }
    })
    await flush()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex')
    // Let req #1 start (180ms debounce)
    await new Promise((r) => setTimeout(r, 240))
    assert.equal(liCalls, 1, 'Finding 1: req #1 fired')
    // Change dir -> triggers req #2 while #1 is still in flight
    setDirOf(dlg, '~/dir-two')
    dlg.render()
    await new Promise((r) => setTimeout(r, 240))
    assert.equal(liCalls, 2, 'Finding 1: req #2 fired')

    // Req #2 returns FIRST: codex only
    d2.resolve({
      preflight: {
        dir_ok: true,
        backend_ok: true,
        agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec,
      },
      inferred_from_config: true,
    })
    await flush()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex')

    // Older req #1 returns LATE: claude only!
    d1.resolve({
      preflight: {
        dir_ok: true,
        backend_ok: true,
        agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec - 5,
      },
      inferred_from_config: true,
    })
    await flush()
    dlg.render()

    // Change dir -> req #3 fails (HTTP 500)
    setDirOf(dlg, '~/dir-three')
    dlg.render()
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    dlg.render()

    assert.equal(checkedKindOf(dlg), 'codex', 'Finding 1: stale out-of-order response must NOT switch Codex to Claude')
    assert.ok(visibleKindsOf(dlg).includes('codex'), 'Finding 1: Codex must stay visible, not hidden by stale response')
    dlg.unmount()
  }

  // Finding 2: reusing cached caps (290s old) must NOT prolong TTL by 5 minutes;
  // 20s later (310s total) a failed preflight must reopen expired 'missing' Codex.
  {
    const realDateNow = Date.now
    let fakeNowMs = 1_750_000_000_000
    Date.now = () => fakeNowMs
    try {
      const checkedAt = Math.floor(fakeNowMs / 1000) - 290
      const hostOld = {
        id: 402,
        name: 'box-402',
        capabilities: {
          herdr: 'installed',
          agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
          checked_at: checkedAt,
        },
      }
      let liCalls = 0
      const dlg = mountDialog({ ...makeProps(402), initialHosts: [hostOld] }, async (_m, path) => {
        if (path === '/api/hosts') return [hostOld]
        if (path.includes('/agent-launch-info')) {
          liCalls++
          if (liCalls === 1) {
            // Reused host cache -> server returns the original checked_at (290s ago)
            return {
              preflight: {
                dir_ok: true,
                backend_ok: true,
                agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
                checked_at: checkedAt,
              },
              inferred_from_config: true,
            }
          }
          throw new Error('HTTP 500')
        }
        return { models: [], source: 'fallback', can_refresh: false }
      })
      await new Promise((r) => setTimeout(r, 240))
      await flush()
      dlg.render()
      assert.deepEqual(visibleKindsOf(dlg), ['claude'], 'Finding 2: initially only Claude shown')

      // Advance clock by 20s -> cached check is now 310s old (> 300s TTL)
      fakeNowMs += 20_000
      setDirOf(dlg, '~/after-expiry')
      dlg.render()
      await new Promise((r) => setTimeout(r, 240))
      await flush()
      dlg.render()
      dlg.render()
      assert.equal(visibleKindsOf(dlg).length, 5, 'Finding 2: after 310s + failed preflight, expired missing agents must reopen (all 5)')
      dlg.unmount()
    } finally {
      Date.now = realDateNow
    }
  }

  // Finding 3: Host A (Codex only) -> click Codex -> switch to Host B (Claude only) ->
  // return to Host A -> Codex must be selected again, NO missing-agent error, submit enabled!
  {
    const nowSec = Math.floor(Date.now() / 1000)
    const hostA = {
      id: 403,
      name: 'host-A',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'missing', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec - 10,
      },
    }
    const hostB = {
      id: 404,
      name: 'host-B',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec - 10,
      },
    }
    const sessA = {
      id: 'sess-403',
      host_id: 403,
      host_name: 'host-A',
      state: 'running',
      persistence: 'herdr',
      meta: { t: 'herdr', workspaces: [] },
    }
    const sessB = {
      id: 'sess-404',
      host_id: 404,
      host_name: 'host-B',
      state: 'running',
      persistence: 'herdr',
      meta: { t: 'herdr', workspaces: [] },
    }
    let hostACodexMissing = false
    const dlg = mountDialog(
      {
        sessions: [sessA, sessB],
        initialSessionId: 'sess-403',
        initialHosts: [hostA, hostB],
        onDone: () => {},
        onOpen: () => {},
        onClose: () => {},
      },
      async (_m, path) => {
        if (path === '/api/hosts') return [hostA, hostB]
        if (path.includes('/sessions/sess-403/agent-launch-info')) {
          return {
            preflight: {
              dir_ok: true,
              backend_ok: true,
              agents: hostACodexMissing
                ? { claude: 'missing', codex: 'missing', devin: 'installed', opencode: 'missing', agy: 'missing' }
                : hostA.capabilities.agents,
              checked_at: nowSec + (hostACodexMissing ? 5 : 1),
            },
            inferred_from_config: true,
          }
        }
        if (path.includes('/sessions/sess-404/agent-launch-info')) {
          return {
            preflight: {
              dir_ok: true,
              backend_ok: true,
              agents: hostB.capabilities.agents,
              checked_at: nowSec + 1,
            },
            inferred_from_config: true,
          }
        }
        return { models: [], source: 'fallback', can_refresh: false }
      },
    )
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex')
    // User explicitly clicks Codex on Host A
    clickKindOf(dlg, 'codex')
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex')

    // Switch to Host B -> auto-selects Claude
    selectSessionOf(dlg, 'sess-404')
    dlg.render()
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'claude', 'Finding 3: Host B auto-selected Claude')

    // Return to Host A -> Codex must be restored immediately (NOT stuck on Host B's Claude!)
    selectSessionOf(dlg, 'sess-403')
    dlg.render()
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'codex', 'Finding 3: returning to Host A must restore Codex')
    const kindErr = findEl(dlg.getTree(), (n) => n.type === 'p' && n.props?.className === 'err new-agent-field-err')
    assert.equal(kindErr, null, 'Finding 3: must NOT show Claude not-installed error on Host A')
    const submitBtn = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
    assert.ok(submitBtn && !submitBtn.props.disabled, 'Finding 3: submit button must be enabled')

    // Sub-case: switch to B, then on returning to A Codex was uninstalled (only Devin left) -> auto-picks Devin!
    selectSessionOf(dlg, 'sess-404')
    dlg.render()
    await flush()
    dlg.render()
    hostACodexMissing = true
    selectSessionOf(dlg, 'sess-403')
    dlg.render()
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    dlg.render()
    assert.equal(checkedKindOf(dlg), 'devin', 'Finding 3b: if previously picked Codex is now gone on Host A, must select shown Devin')
    dlg.unmount()
  }

  // A picked agent survives a trip to another host even when the first host offers several,
  // and the other host's newer check never decides what this host offers.
  {
    const nowSec = Math.floor(Date.now() / 1000)
    const only = (...on) => Object.fromEntries(['claude', 'codex', 'devin', 'opencode', 'agy'].map((k) => [k, on.includes(k) ? 'installed' : 'missing']))
    const mkHost = (id, agents, at) => ({ id, name: `box-${id}`, capabilities: { herdr: 'installed', agents, checked_at: at } })
    const mkSess = (id) => ({ id: `sess-${id}`, host_id: id, host_name: `box-${id}`, state: 'running', persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } })
    const hosts = [mkHost(411, only('claude', 'codex'), nowSec - 60), mkHost(412, only('claude'), nowSec - 1)]
    const dlg = mountDialog(
      { sessions: [mkSess(411), mkSess(412)], initialSessionId: 'sess-411', initialHosts: hosts, onDone: () => {}, onOpen: () => {}, onClose: () => {} },
      async (_m, path) => {
        if (path === '/api/hosts') return hosts
        if (path.includes('/agent-launch-info')) {
          const h = path.includes('sess-411') ? hosts[0] : hosts[1]
          return { preflight: { dir_ok: true, backend_ok: true, ...h.capabilities }, inferred_from_config: true }
        }
        return { models: [], source: 'fallback', can_refresh: false }
      },
    )
    const settle = async () => {
      dlg.render()
      await new Promise((r) => setTimeout(r, 240))
      await flush()
      dlg.render()
      dlg.render()
    }
    await settle()
    clickKindOf(dlg, 'codex')
    await settle()
    selectSessionOf(dlg, 'sess-412')
    await settle()
    assert.equal(checkedKindOf(dlg), 'claude', 'the other host only has Claude Code')
    selectSessionOf(dlg, 'sess-411')
    await settle()
    assert.deepEqual(visibleKindsOf(dlg), ['claude', 'codex'])
    assert.equal(checkedKindOf(dlg), 'codex', 'back on the first host, the agent picked there is selected again')
    dlg.unmount()
  }

  // A folder's answer that repeats an old check neither blocks nor replaces a picked agent:
  // `laterFolder` says what the check in the second folder finds (null: it fails).
  for (const laterFolder of ['installed', null]) {
    const realDateNow = Date.now
    let fakeNowMs = 1_750_000_000_000
    Date.now = () => fakeNowMs
    try {
      const checkedAt = Math.floor(fakeNowMs / 1000) - 290
      const agents = { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' }
      const host = { id: 413, name: 'box-413', capabilities: { herdr: 'installed', agents, checked_at: checkedAt } }
      const dlg = mountDialog({ ...makeProps(413), initialHosts: [host] }, async (_m, path) => {
        if (path === '/api/hosts') return [host]
        if (path.includes('/agent-launch-info')) {
          if (!path.includes('folder-b')) return { preflight: { dir_ok: true, backend_ok: true, agents, checked_at: checkedAt }, inferred_from_config: true }
          if (!laterFolder) throw new Error('HTTP 500')
          return { preflight: { dir_ok: true, backend_ok: true, agents: { ...agents, codex: laterFolder }, checked_at: Math.floor(fakeNowMs / 1000) }, inferred_from_config: true }
        }
        return { models: [{ value: 'gpt-5', label: 'gpt-5', efforts: [] }], source: 'fallback', can_refresh: false }
      })
      const settle = async () => {
        dlg.render()
        await new Promise((r) => setTimeout(r, 240))
        await flush()
        dlg.render()
        dlg.render()
      }
      await settle()
      assert.deepEqual(visibleKindsOf(dlg), ['claude'])
      fakeNowMs += 20_000
      setDirOf(dlg, '~/folder-b')
      await settle()
      clickKindOf(dlg, 'codex')
      await settle()
      dlg.modelListbox().props.onChange('gpt-5')
      dlg.render()
      setDirOf(dlg, '~/folder-a')
      await settle()
      const label = `second folder: ${laterFolder ?? 'check failed'}`
      assert.equal(checkedKindOf(dlg), 'codex', `${label}: the picked agent stays`)
      assert.equal(dlg.modelListbox().props.value, 'gpt-5', `${label}: the picked model stays`)
      assert.equal(findEl(dlg.getTree(), (n) => n.type === 'p' && n.props?.className === 'err new-agent-field-err'), null, `${label}: no "not installed" error`)
      const submit = findEl(dlg.getTree(), (n) => n.type === 'button' && n.props?.type === 'submit')
      assert.ok(submit && !submit.props.disabled, `${label}: Start stays enabled`)
      dlg.unmount()
    } finally {
      Date.now = realDateNow
    }
  }

  // Finding 7 (mounted UI): 2.1.320 typing `best` in Custom model shows "Follow host config" (not Medium/Model default)
  {
    const prevRAF = globalThis.requestAnimationFrame
    globalThis.requestAnimationFrame = () => 0
    try {
      const nowSec = Math.floor(Date.now() / 1000)
      const host320 = {
        id: 405,
        name: 'box-405',
        capabilities: {
          herdr: 'installed',
          agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
          checked_at: nowSec - 10,
        },
      }
      const dlg = mountDialog({ ...makeProps(405), initialHosts: [host320] }, async (_m, path) => {
        if (path === '/api/hosts') return [host320]
        if (path.includes('/agent-launch-info')) {
          return {
            models: {
              claude: {
                model: 'claude-opus-5-5',
                effort: 'medium',
                source: 'default',
                effort_source: 'model',
                alias_targets: {
                  default: 'claude-opus-5-5',
                  best: 'unknown',
                  opus: 'claude-opus-5-5',
                  sonnet: 'claude-sonnet-5-5',
                  haiku: 'claude-haiku-5-5',
                  fable: 'unknown',
                },
              },
            },
            preflight: { dir_ok: true, backend_ok: true, agents: host320.capabilities.agents, checked_at: nowSec },
            inferred_from_config: true,
          }
        }
        return { models: [{ value: 'opus', label: 'Opus 5.5' }], source: 'fallback', can_refresh: false }
      })
      await new Promise((r) => setTimeout(r, 240))
      await flush()
      dlg.render()
      dlg.modelListbox().props.onChange('__custom__')
      dlg.render()
      const customInp = findEl(dlg.getTree(), (n) => n.type === 'input' && n.props?.className === 'input new-agent-model-custom')
      assert.ok(customInp, 'expected custom model input')
      customInp.props.onChange({ target: { value: 'best' } })
      dlg.render()
      const effLb = dlg.effortListbox()
      assert.ok(effLb && !effLb.props.disabled, 'Finding 7 UI: unknown alias must not block effort choices')
      assert.equal(textOf(effLb.props.triggerContent), 'newAgent.modelDefault', 'Finding 7 UI: unknown alias best must show Follow host config')
      dlg.unmount()
    } finally {
      globalThis.requestAnimationFrame = prevRAF
    }
  }

  // Finding 5 & 6 (mounted UI):
  // - Opus 4.6 + raw CLAUDE_CODE_EFFORT_LEVEL=xhigh shows High on default, XHigh after picking Sonnet 5.5
  // - Foundry 2.1.348 picking Haiku disables thinking level (Unsupported)
  {
    const nowSec = Math.floor(Date.now() / 1000)
    const host = {
      id: 406,
      name: 'box-406',
      capabilities: {
        herdr: 'installed',
        agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'missing', agy: 'missing' },
        checked_at: nowSec - 10,
      },
    }
    const dlg = mountDialog({ ...makeProps(406), initialHosts: [host] }, async (_m, path) => {
      if (path === '/api/hosts') return [host]
      if (path.includes('/agent-launch-info')) {
        return {
          models: {
            claude: {
              model: 'claude-opus-4-6',
              effort: 'xhigh',
              source: 'config',
              effort_source: 'env',
              effort_env: 'CLAUDE_CODE_EFFORT_LEVEL',
              alias_targets: {
                default: 'claude-opus-5-5',
                best: 'claude-opus-5-5',
                opus: 'claude-opus-5-5',
                sonnet: 'claude-sonnet-5-5',
                haiku: 'claude-haiku-4-5',
                fable: 'claude-fable-5-2',
              },
            },
          },
          preflight: { dir_ok: true, backend_ok: true, agents: host.capabilities.agents, checked_at: nowSec },
          inferred_from_config: true,
        }
      }
      return {
        models: [
          { value: 'opus', label: 'Opus 5.5' },
          { value: 'sonnet', label: 'Sonnet 5.5' },
          { value: 'haiku', label: 'Haiku' },
        ],
        source: 'fallback',
        can_refresh: false,
      }
    })
    await new Promise((r) => setTimeout(r, 240))
    await flush()
    dlg.render()
    assert.ok(textOf(dlg.effortListbox().props.triggerContent).includes('High'), 'Finding 5 UI: Opus 4.6 default lowers xhigh -> High')
    dlg.modelListbox().props.onChange('sonnet')
    dlg.render()
    assert.ok(textOf(dlg.effortListbox().props.triggerContent).includes('Xhigh'), 'Finding 5 UI: switching to Sonnet 5.5 shows XHigh')
    dlg.modelListbox().props.onChange('haiku')
    dlg.render()
    assert.equal(dlg.effortListbox().props.disabled, true, 'Finding 6 UI: Foundry Haiku disables thinking level')
    assert.equal(textOf(dlg.effortListbox().props.triggerContent), 'newAgent.effortUnsupported', 'Finding 6 UI: Foundry Haiku shows Unsupported')
    dlg.unmount()
  }
}

console.log('new agent model auto-fetch & refresh tests: ok')
