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
assert.equal(policy.shouldAutoFetchAgentModels('claude'), false)
assert.equal(policy.shouldAutoFetchAgentModels('codex'), false)
assert.equal(policy.shouldAutoFetchAgentModels('devin'), false)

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
    'const useEffect = (...a) => globalThis.__namReact.useEffect(...a), useMemo = (...a) => globalThis.__namReact.useMemo(...a), useRef = (...a) => globalThis.__namReact.useRef(...a), useState = (...a) => globalThis.__namReact.useState(...a);\n',
  )
  .replace(
    /^import \{[^}]+\} from 'lucide-react'\r?\n/m,
    'const Bot = () => null, Check = () => null, ChevronDown = () => null, Copy = () => null, Download = () => null, Folder = () => null, GitFork = () => null, History = () => null, Plus = () => null, RefreshCw = () => null, RotateCw = () => null, Search = () => null, X = () => null;\n',
  )
  .replace(
    /^import \{[^}]+\} from '\.\.\/api'\r?\n/m,
    'const api = (...a) => globalThis.__namApi(...a), ApiError = globalThis.__namApiError, authGen = () => 0, errorText = (e) => String(e);\n',
  )
  .replace(/^import \{ createMuxSession \} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = async () => ({});\n')
  .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const formatShortDate = (ms) => String(ms), t = (k) => k;\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m,
    'const Confirm = () => null, copyText = async () => true, Dialog = ({ children }) => React.createElement("div", { role: "dialog" }, children), Menu = ({ button, items }) => React.createElement("div", { "data-menu": true, "data-items": items }, button(false, () => {})), useToast = () => () => {};\n',
  )
  .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
  .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p });\n')
  .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = ({ provider }) => React.createElement("span", { "data-provider": provider });\n')
  .replace(
    /^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m,
    'const inferModelProvider = () => null, resolveModelProvider = (m) => m?.provider || null;\n',
  )
  .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = { get: () => null, set: () => {} };\n')
  .replace(/^import \{ AgentGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null;\n')
  .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
  .replace(/^import \{[^}]*SessionOptionRow[^}]*\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, SessionOptionRow = ({ session, hostOnly }) => React.createElement("span", null, [session.host_name, !hostOnly && (session.display_name || session.mux_session), session.persistence].filter(Boolean).join(" · "));\n')
  .replace(/^import \{ sessionOptionLabel \} from '\.\/sessionName'\r?\n/m, 'const sessionOptionLabel = (s) => [s.host_name, s.display_name || s.mux_session, s.persistence].filter(Boolean).join(" · ");\n')
  .replace(/^import \{[^}]+\} from '\.\/openPickerLogic'\r?\n/m, 'const hostMuxAvailability = () => ({ herdr: false, tmux: false, unknown: false }), resolveHostNewMuxOptions = () => [];\n')
  .replace(/^import \{[^}]+\} from '\.\/sessionRenamePolicy'\r?\n/m, 'const isDuplicateMuxName = () => false, newSessionNameErrorKey = () => "", tmuxNormalizedPreview = () => null;\n')
  .replace(/^import \{ RemoteDirPickerDialog \} from '\.\/RemoteDirPickerDialog'\r?\n/m, 'const RemoteDirPickerDialog = () => null;\n')
  .replace(/^import \{ WorktreePickerDialog \} from '\.\/WorktreePickerDialog'\r?\n/m, 'const WorktreePickerDialog = () => null;\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeCache'\r?\n/m, 'const fetchHostWorktrees = async () => null, recordCreatedWorktree = () => {};\n')
  .replace(/^import \{[^}]+\} from '\.\/worktreeLogic'\r?\n/m, 'const computeScopeDirs = (d) => [d];\n')
  .replace(
    /^import \{[\s\S]*?\} from '\.\/newAgentPolicy'\r?\n/m,
    'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, isBadFolderFormatError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupModel, matchRunningAgentSession, modelRefreshErrorKey, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveHostAgentKinds, shouldAutoFetchAgentModels, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__namPolicy;\n',
  )
  .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const pickInstallHerdrTarget = (list) => list.find((h) => h.capabilities?.herdr !== "installed") ?? null;\n')
  .replace(/^import \{ normalizeSendText \} from '\.\/sendText'\r?\n/m, 'const normalizeSendText = (s) => s;\n')
  .replace(
    /^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m,
    'const resolveInitialAgentSession = (opts) => ({ sid: opts?.herdrs?.[0]?.id || "" });\n',
  )
  .replace(/^import \{[^}]+\} from '\.\/quickNewPolicy'\r?\n/m, 'const formatQuickNewModel = () => "", formatShortQuickDir = (d) => d, mergePreflightAgents = (a) => a, recordQuickNewTarget = () => {};\n')
  .replace(/^import type \{[^}]+\} from '\.\/QuickNewOverlay'\r?\n/m, '')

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
  const modelTrigger = () => findEl(tree, (n) => n.type === 'button' && n.props?.id === 'new-agent-model-select')
  const refreshBtn = () => findEl(tree, (n) => n.type === 'button' && n.props?.className === 'new-agent-model-refresh')
  const modelMenuItems = () => {
    const m = findEl(tree, (n) => n.props?.['data-menu'] === true)
    assert.ok(m, 'model menu not found')
    return m.props['data-items']()
  }
  const statusNotice = () => {
    const p = findEl(tree, (n) => n.type === 'p' && n.props?.role === 'status')
    return p ? textOf(p) : ''
  }

  render()
  return { render, unmount, getTree, selectKind, modelTrigger, refreshBtn, modelMenuItems, statusNotice, unmountedWrites }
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
  assert.ok(
    dlg.modelMenuItems().some((it) => it.label === 'opencode-go/deepseek-v4-pro'),
    'auto-fetched model must appear in dropdown menu immediately',
  )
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
    dlg.modelMenuItems().some((it) => it.label === 'anthropic/claude-opus-5-5'),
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
  assert.ok(dlg.modelMenuItems().some((it) => it.label === 'opencode-go/deepseek-v4-pro'))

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
  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelFetching')

  // In-flight refresh fails with a network error -> notice shown AND cached list restored via cache GET.
  dManual.reject(new FakeApiError('network', 'offline'))
  await flush()
  dlg.render()

  assert.equal(ocRefreshCalls, 1, 'failure recovery must not trigger a new remote refresh=1')
  assert.equal(ocCacheCalls, 2, 'failure recovery must re-read cached models without refresh=1')
  assert.equal(dlg.statusNotice(), 'newAgent.modelRefreshCommandFailed')
  assert.equal(textOf(dlg.modelTrigger()), 'newAgent.modelDefault')
  assert.ok(dlg.refreshBtn() && !dlg.refreshBtn().props.disabled, 'refresh button re-enabled after error')
  assert.ok(
    dlg.modelMenuItems().some((it) => it.label === 'opencode-go/deepseek-v4-pro'),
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
  assert.equal(agyCacheCalls, 2, 'timeout recovery must re-read cached models without refresh=1')
  assert.equal(dlg2.statusNotice(), 'newAgent.modelRefreshTimeout')
  assert.ok(
    dlg2.modelMenuItems().some((it) => it.label === 'Gemini 4 Neon (High)'),
    'reopened dialog must restore cached models after in-flight timeout',
  )
  assert.deepEqual(dlg1.unmountedWrites, [], 'closed dialog must never receive state updates')
  dlg2.unmount()
}

console.log('new agent model auto-fetch & refresh tests: ok')
