import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const srcPath = fileURLToPath(new URL('../src/terminal/newAgentPolicy.ts', import.meta.url))
const src = readFileSync(srcPath, 'utf8')
const { outputText } = ts.transpileModule(src, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const policyMod = await import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
const {
  STARTABLE_AGENT_KINDS,
  resolveHostAgentKinds,
  pickDefaultAgentKind,
  readLastKindForHost,
  writeLastKindForHost,
  agentSupportsStartupModel,
  shouldAutoFetchAgentModels,
  agentModelFlightKey,
  modelRefreshErrorKey,
  AgentModelFlightTracker,
  isValidStartupModel,
  resolveProvisionalEntry,
} = policyMod

const tabPolicySrc = readFileSync(fileURLToPath(new URL('../src/terminal/agentTabPolicy.ts', import.meta.url)), 'utf8')
const tabPolicyOut = ts.transpileModule(tabPolicySrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
}).outputText
const { openAgentTab } = await import(
  `data:text/javascript;base64,${Buffer.from(tabPolicyOut).toString('base64')}`
)

// 1. Host agent kind filtering:
// - Unknown / old cached data / empty map / all-unknown -> show all 5 kinds.
for (const agents of [
  undefined,
  null,
  {},
  { claude: 'unknown', codex: 'unknown', opencode: 'unknown', agy: 'unknown', devin: 'unknown' },
]) {
  assert.deepEqual(resolveHostAgentKinds(agents), {
    kinds: [...STARTABLE_AGENT_KINDS],
    known: false,
    unknownKinds: [],
    piInstalled: false,
  })
}

// - Known detection excludes confirmed 'missing' kinds (pi reported separately via piInstalled) while keeping 'installed' and 'unknown'.
assert.deepEqual(
  resolveHostAgentKinds({
    devin: 'installed',
    codex: 'installed',
    claude: 'missing',
    opencode: 'missing',
    agy: 'missing',
    pi: 'installed',
  }),
  { kinds: ['codex', 'devin'], known: true, unknownKinds: [], piInstalled: true },
)

// - Pi-only host: kinds is empty, known is true, unknownKinds is empty, piInstalled is true (B38).
assert.deepEqual(
  resolveHostAgentKinds({
    claude: 'missing',
    codex: 'missing',
    opencode: 'missing',
    agy: 'missing',
    devin: 'missing',
    pi: 'installed',
  }),
  { kinds: [], known: true, unknownKinds: [], piInstalled: true },
)

// - Partial detection keeps 'unknown'/omitted kinds selectable and flags them in unknownKinds (C10).
assert.deepEqual(
  resolveHostAgentKinds({
    codex: 'installed',
    opencode: 'missing',
    devin: 'missing',
    claude: 'unknown',
  }),
  { kinds: ['claude', 'codex', 'agy'], known: true, unknownKinds: ['claude', 'agy'], piInstalled: false },
)
// Default picks confirmed-installed kind over unchecked kind when no per-host history exists.
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'agy'], null, ['claude', 'agy']), 'codex')

// - None installed -> empty kinds with known: true (UI renders explanation instead of empty list).
assert.deepEqual(
  resolveHostAgentKinds({
    claude: 'missing',
    codex: 'missing',
    opencode: 'missing',
    agy: 'missing',
    devin: 'missing',
    pi: 'missing',
  }),
  { kinds: [], known: true, unknownKinds: [], piInstalled: false },
)

// 2. Default kind selection rules:
// - Uses last kind for host when installed.
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], 'devin'), 'devin')
assert.equal(pickDefaultAgentKind(['codex', 'opencode'], 'opencode'), 'opencode')

// - Falls back to canonical order (claude -> codex -> devin -> opencode -> agy) when last kind is missing or unset.
assert.equal(pickDefaultAgentKind(['claude', 'codex'], 'devin'), 'claude')
assert.equal(pickDefaultAgentKind(['codex', 'agy', 'devin'], null), 'codex')
assert.equal(pickDefaultAgentKind(['opencode', 'devin'], 'claude'), 'devin')
assert.equal(pickDefaultAgentKind(['agy', 'opencode'], undefined), 'opencode')
assert.equal(pickDefaultAgentKind(['agy'], undefined), 'agy')
assert.equal(pickDefaultAgentKind([], 'claude'), null)

// 3. Per-host last-used kind storage (different hosts keep separate defaults).
const mem = new Map()
const store = {
  get: (k) => mem.get(k) ?? null,
  set: (k, v) => mem.set(k, v),
}
assert.equal(readLastKindForHost(store, 1), null)
writeLastKindForHost(store, 1, 'codex')
writeLastKindForHost(store, 2, 'devin')
assert.equal(readLastKindForHost(store, 1), 'codex')
assert.equal(readLastKindForHost(store, 2), 'devin')
assert.equal(readLastKindForHost(store, 3), null)
// Host 1 picks codex; host 2 (if devin uninstalled, only claude+agy) falls back to claude; host 3 defaults to claude.
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], readLastKindForHost(store, 1)), 'codex')
assert.equal(pickDefaultAgentKind(['claude', 'agy'], readLastKindForHost(store, 2)), 'claude')
assert.equal(pickDefaultAgentKind(['claude', 'codex', 'devin'], readLastKindForHost(store, 3)), 'claude')

// 4. Model field support and validation.
for (const k of STARTABLE_AGENT_KINDS) {
  assert.equal(agentSupportsStartupModel(k), true, `expected ${k} to support startup model`)
}
assert.equal(agentSupportsStartupModel(null), false)
for (const ok of ['', 'opus', 'opus[1m]', 'claude-opus-5-5', 'gpt-5.3-codex', 'opencode-go/deepseek-v4-pro', 'gemini-4-neon-high', 'swe-2-high']) {
  assert.equal(isValidStartupModel(ok), true, `valid model rejected: ${ok}`)
}
for (const bad of ['-m', '--evil', 'opus; rm -rf /', 'gpt$(id)', 'gpt`id`', 'a | b', 'Opus 5.5', 'a\nb']) {
  assert.equal(isValidStartupModel(bad), false, `invalid model accepted: ${bad}`)
}

// 5. Starting a new agent while another agent is already open switches immediately
//    to the new pane (pinned tab + provisional entry before herdr/sessions catches up).
{
  const sess = { id: 'sess1', host_id: 1, persistence: 'herdr', mux_session: 'corraltest' }
  const existingEntry = { key: '1|corraltest|w1:p1', s: sess, pane: 'w1:p1' }
  const initialTabs = [{ id: 'tab-1', key: existingEntry.key, s: sess.id, pane: 'w1:p1' }]
  let seq = 1
  const newKey = '1|corraltest|w2:p1'
  const arriving = {
    s: sess,
    pane: 'w2:p1',
    key: newKey,
    until: Date.now() + 30000,
    openInSplit: false,
    kind: 'opencode',
    label: 'proj',
    dir: '~/proj',
  }
  const tabRes = openAgentTab(
    initialTabs,
    'tab-1',
    { key: newKey, s: sess.id, pane: 'w2:p1' },
    'pinned',
    () => `tab-${++seq}`,
    new Set([existingEntry.key]),
  )
  assert.equal(tabRes.tabs.length, 2, 'new agent opens a new pinned tab alongside the previously open agent')
  assert.equal(tabRes.front, 'tab-2', 'front tab switches immediately to the newly started agent')
  assert.equal(tabRes.tabs[1].key, newKey)

  // Before entries includes w2:p1, picked is undefined -> provisional entry resolves immediately.
  const pick = { s: sess.id, pane: 'w2:p1', key: newKey }
  const prov = resolveProvisionalEntry(pick, undefined, arriving)
  assert.deepEqual(prov, { key: newKey, s: sess, pane: 'w2:p1' })

  // If user switches back to the old agent tab while arriving, provisional does NOT hijack it.
  assert.equal(resolveProvisionalEntry({ s: sess.id, pane: 'w1:p1', key: existingEntry.key }, existingEntry, arriving), undefined)
  assert.equal(resolveProvisionalEntry({ s: sess.id, pane: 'w1:p1', key: existingEntry.key }, undefined, arriving), undefined)

  // Once entries includes w2:p1 (picked is defined), provisional steps aside cleanly.
  const realEntry = { key: newKey, s: sess, pane: 'w2:p1' }
  assert.equal(resolveProvisionalEntry(pick, realEntry, arriving), undefined)
}

// 6. Static wiring checks on NewAgentDialog, AgentsChat, i18n, and responsive/touch CSS.
const newAgentTsx = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const agentsChatTsx = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const sendTs = readFileSync(fileURLToPath(new URL('../src/terminal/conversationSend.ts', import.meta.url)), 'utf8') // refusal wording lives in the shared send path
const i18nTs = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

assert.match(newAgentTsx, /resolveHostAgentKinds/)
assert.match(newAgentTsx, /pickDefaultAgentKind/)
assert.match(newAgentTsx, /writeLastKindForHost/)
assert.match(newAgentTsx, /agent-models\?kind=/)
assert.match(newAgentTsx, /newAgent\.noneInstalled/)
assert.match(newAgentTsx, /newAgent\.modelDefault/)
assert.match(agentsChatTsx, /resolveProvisionalEntry\(pick, picked, arriving\)/)
assert.match(agentsChatTsx, /choose\(existing \?\? \{ key, s, pane: pane \|\| undefined \}, 'tab'\)/)
assert.match(i18nTs, /'newAgent\.noneInstalled':/)
assert.match(i18nTs, /'newAgent\.modelDefault': '跟随主机配置'/)
assert.match(i18nTs, /'newAgent\.modelDefault': 'Follow host config'/)
assert.match(i18nTs, /'convo\.startingAgent':/)
assert.match(termCss, /\.new-agent-kinds \{\s*display: grid;\s*grid-auto-flow: column;\s*grid-auto-columns: minmax\(0, 1fr\);/)
assert.match(termCss, /@container new-agent \(max-width: 459\.98px\) \{[\s\S]*?\.new-agent-kinds\[data-count='5'\] \{[^}]*grid-template-columns: repeat\(6, minmax\(0, 1fr\)\);/)
assert.match(termCss, /@container new-agent \(max-width: 459\.98px\) \{[\s\S]*?\.new-agent-kinds\[data-count='4'\] \{[^}]*grid-template-columns: repeat\(2, minmax\(0, 1fr\)\);/)
assert.doesNotMatch(termCss, /\.new-agent-kinds button > span \{[^}]*text-overflow:\s*ellipsis/)
assert.doesNotMatch(termCss, /\.new-agent-kind-name \{[^}]*text-overflow:\s*ellipsis/)
assert.match(termCss, /\.new-agent-kinds button, \.new-agent-more-toggle \{ min-height: 44px; \}/)
assert.match(newAgentTsx, /role="radiogroup"/)
assert.match(newAgentTsx, /role="radio"/)
assert.match(newAgentTsx, /tabIndex=\{tabbable \? 0 : -1\}/)
assert.match(newAgentTsx, /e\.key === 'ArrowRight' \|\| e\.key === 'ArrowDown'/)
assert.match(agentsChatTsx, /agents\.onlyMineAria/)
assert.match(agentsChatTsx, /agents\.onlyMineCount/)
assert.match(i18nTs, /'agents\.onlyMineCount': '等你处理 \{n\}'/)
assert.match(i18nTs, /'agents\.onlyMineCount': 'Needs you \{n\}'/)
assert.match(i18nTs, /'agents\.onlyMineAria': '只看等你处理的智能体（\{n\} 个）'/)

// 7. Regression guards for code-review items:
// - NewAgentDialog model reset/fetch effect depends on stable sessId/sessHostId (and NOT tab, C14), not the polled sess object.
assert.match(newAgentTsx, /const sessId = sess\?\.id/)
assert.match(newAgentTsx, /const sessHostId = sess\?\.host_id/)
assert.match(newAgentTsx, /\}, \[sessId, sessHostId, kind, noneInstalled, modelRetryTick\]\)/)
// - Closing a newly started provisional tab marks it `tabClosed` (never re-opens on poll, keeps draft for migration),
//   while explicitly closing the agent removes its arriving record.
assert.match(agentsChatTsx, /closedKeys\.has\(item\.key\) && !item\.tabClosed/)
assert.match(agentsChatTsx, /if \(item\.key === key\) \{\s*next\.delete\(reqId\)/)
// - Stuck OpenCode picker reports explicit error instead of claiming exit.
assert.match(sendTs, /if \(e\.code === 'opencode_picker_open'\) return t\('convo\.err\.opencodePickerOpen'\)/)
assert.match(i18nTs, /'convo\.err\.opencodePickerOpen':/)
// - NewAgentDialog keeps dialog open on failure, displays prominent Chinese error alert,
//   and preserves idempotency key on network/timeout/unknown/in_progress while resetting on clean retries.
assert.match(newAgentTsx, /busy=\{busy\}[\s\S]{0,80}className=\{['"]new-agent-dialog['"]/)
assert.match(newAgentTsx, /className="err new-agent-err" role="alert"/)
assert.match(newAgentTsx, /newAgent\.shellNotReady/)
assert.match(newAgentTsx, /newAgent\.herdrNoAnswer/)
assert.match(newAgentTsx, /isUncertainNewAgentError\(errCode\)/)
assert.match(newAgentTsx, /if \(!shouldPreserveNewAgentKey\(err instanceof ApiError \? err : undefined\)\) \{\s*keyFor\.sig = ''/)
assert.match(i18nTs, /'newAgent\.shellNotReady':/)
assert.match(i18nTs, /'newAgent\.herdrNoAnswer':/)
assert.match(i18nTs, /'newAgent\.sshBusy':/)

// 8. Rules-of-Hooks guard for NewAgentDialog:
// (a) AST check: every React hook call in NewAgentDialog must appear before the first early return.
{
  const sf = ts.createSourceFile('newAgent.tsx', newAgentTsx, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  let fnNode = null
  const findFn = (node) => {
    if (ts.isFunctionDeclaration(node) && node.name?.text === 'NewAgentDialog') {
      fnNode = node
      return
    }
    ts.forEachChild(node, findFn)
  }
  findFn(sf)
  assert.ok(fnNode?.body, 'expected NewAgentDialog function body')

  let firstReturnPos = Infinity
  const findFirstReturn = (node) => {
    if (node !== fnNode && (ts.isFunctionLike(node))) return
    if (ts.isReturnStatement(node) && node.pos < firstReturnPos) firstReturnPos = node.pos
    ts.forEachChild(node, findFirstReturn)
  }
  findFirstReturn(fnNode.body)
  assert.ok(Number.isFinite(firstReturnPos), 'expected return statement inside NewAgentDialog')

  const lateHooks = []
  const findHooks = (node) => {
    if (node !== fnNode && ts.isFunctionLike(node)) return
    if (ts.isCallExpression(node) && ts.isIdentifier(node.expression) && /^use[A-Z]/.test(node.expression.text)) {
      if (node.pos > firstReturnPos) {
        const line = sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1
        lateHooks.push(`${node.expression.text} at line ${line}`)
      }
    }
    ts.forEachChild(node, findHooks)
  }
  findHooks(fnNode.body)
  assert.deepEqual(lateHooks, [], `NewAgentDialog has hooks after an early return: ${lateHooks.join(', ')}`)
}

// (b) Behavioral test: rendering NewAgentDialog on a host with no session and clicking
// "choose other host" switches to the main form without changing hook count.
{
  const patchedNewAgent = newAgentTsx
    .replace(/^import \{[^}]+\} from 'react'\r?\n/m, 'const { useEffect, useMemo, useRef, useState } = globalThis.__naReact; const useCallback = (f) => f;\n')
    .replace(/^import \{ createPortal \} from 'react-dom'\r?\n/m, 'const createPortal = (node) => node;\n')
    .replace(/^import \{[^}]+\} from 'lucide-react'\r?\n/m, 'const ArrowLeft = () => null, Bot = () => null, Check = () => null, ChevronDown = () => null, Copy = () => null, Download = () => null, Folder = () => null, FolderPlus = () => null, Gauge = () => null, GitBranch = () => null, GitFork = () => null, History = () => null, Lightbulb = () => null, Loader2 = () => null, Monitor = () => null, MoreHorizontal = () => null, Paperclip = () => null, Plus = () => null, RefreshCw = () => null, RotateCw = () => null, Search = () => null, Shield = () => null, Square = () => null, X = () => null;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/api'\r?\n/m, 'const api = async () => ({}), ApiError = class extends Error {}, authGen = () => 0, errorText = (e) => String(e);\n')
    .replace(/^import \{ createMuxSession \} from '\.\.\/connect'\r?\n/m, 'const createMuxSession = async () => ({});\n')
    .replace(/^import \{[^}]+\} from '\.\.\/i18n'\r?\n/m, 'const effortName = (e) => e, formatShortDate = (ms) => String(ms), t = (k) => k;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/components\/ui'\r?\n/m, 'const Confirm = () => null, copyText = async () => true, Dialog = ({ children }) => children, isCoarse = () => false, Menu = ({ button }) => button(false, () => {}), MenuLayer = () => null, useToast = () => () => {};\n')
    .replace(/^import \{ CorralMascot[^}]*\} from '\.\.\/components\/CorralMascot'\r?\n/m, 'const CorralMascot = () => null;\n')
    .replace(/^import \{ HerdrInstallDialog \} from '\.\.\/components\/HerdrInstallDialog'\r?\n/m, 'const HerdrInstallDialog = () => null;\n')
    .replace(/^import \{ ListboxSelect[^}]*\} from '\.\.\/components\/ListboxSelect'\r?\n/m, 'const ListboxSelect = (p) => React.createElement("div", { "data-listbox": true, ...p });\n')
    .replace(/^import \{ LlmProviderIcon \} from '\.\.\/components\/LlmProviderIcon'\r?\n/m, 'const LlmProviderIcon = () => null;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/lib\/llmProviders'\r?\n/m, 'const inferModelProvider = () => null, resolveModelProvider = () => null;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/storage'\r?\n/m, 'const local = { get: () => null, set: () => {} }, storageUser = () => 1;\n')
    .replace(/^import \{[^}]+\} from '\.\.\/prefs'\r?\n/m, 'const isDark = () => false, usePrefs = () => ({ composerEnter: "send" });\n')
    .replace(/^import \{ AgentGlyph, ModelGlyph \} from '\.\/agentIcons'\r?\n/m, 'const AgentGlyph = () => null, ModelGlyph = () => null;\n')
    .replace(/^import \{ NewAgentHarnessModelPicker[^}]*\} from '\.\/NewAgentHarnessModelPicker'\r?\n/m, 'const NewAgentHarnessModelPicker = (p) => React.createElement("button", { id: "new-agent-model-select", "data-hm-picker": true, ...p }, p.closedModelText ?? null);\n')
    .replace(/^import \{ SafeMarkdown \} from '\.\/markdown'\r?\n/m, 'const SafeMarkdown = () => null;\n')
    .replace(/^import \{ paneName \} from '\.\/agents'\r?\n/m, 'const paneName = () => "";\n')
    .replace(/^import \{[^}]*SessionOptionRow[^}]*\} from '\.\/muxIcons'\r?\n/m, 'const MuxBadge = () => null, MuxIcon = () => null, SessionOptionRow = () => null;\n')
    .replace(/^import \{ sessionOptionLabel(?:,\s*sessionOptionParts)? \} from '\.\/sessionName'\r?\n/m, 'const sessionOptionParts = (s) => ({ mux: s.persistence === "tmux" || s.persistence === "herdr" ? s.persistence : undefined, host: s.host_name || "", name: s.display_name || s.mux_session || "", fullText: s.host_name || "" }); const sessionOptionLabel = (s) => s.host_name || "";\n')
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
    .replace(/^import \{[^}]*\} from '\.\/newAgentPolicy'\r?\n/m, 'const { AGENT_INSTALL_GUIDES, agentModelFlightKey, AgentModelFlightTracker, agentSupportsStartupModel, agyAcpReasonI18nKey, agyCorraldSetupActionForReason, agyCorraldSetupCtaI18nKey, buildDiscoveredShellOpenChoice, canForkHistoryKind, classifyNewAgentSessions, collectRunningAgentSessions, collectRunningOpenCodeDirs, computeHostDefaultDir, computeHostDirs, computeHistoryTimeBounds, decideHistoryEnterAction, dedupeHostDirs, discoveredShellOptionValue, extractRepoBasename, filterAttachableDiscoveredShells, findCrossHostMatchingDirs, findExistingSessionForDiscoveredShell, findMatchingDiscoveredShellForName, formatClaudeModelDisplay, formatDisplayDir, formatHistoryProjectParts, formatShortDir, historyRowKey, isAgentModelCacheStale, isBadFolderFormatError, isDiscoveredShellChoice, isHostAcpEntryEligible, isInteractiveEnterTarget, isPrePaneCreateStage, isPrePaneUnknownNewAgentError, isReadyHerdrMeta, isUncertainNewAgentError, isValidAgentDir, isValidStartupEffort, isValidStartupModel, localDayKey, matchRunningAgentSession, mergePreflightAgents, modelRefreshErrorKey, newAgentRequestSig, normalizeComparableTmuxSocket, normalizeLaunchDir, normalizeLaunchInfoResponse, openCodeDisplayModelName, openCodeGroupInfo, pickDefaultAgentKind, readLastKindForHost, reconcileUncertainNewAgent, resolveAgyAcpAvailability, resolveClaudeAliasModel, resolveEffortState, resolveHistorySearchRow, resolveHistorySelection, resolveHostAgentKinds, resolveHostOptionDirHint, resolveNewAgentBrowseTarget, resolveNewAgentDraft, resolveNewAgentLaunchParams, resolveNewAgentLaunchStages, shouldAutoFetchAgentModels, shouldPreserveNewAgentKey, splitHighlightSegments, STARTABLE_AGENT_KINDS, writeLastKindForHost, writeRecentDirForHost } = globalThis.__naPolicy;\n')
    .replace(/^export \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
    .replace(/^import type \{[^}]*\} from '\.\/newAgentIntent'\r?\n/m, '')
    .replace(/^import \{ pickInstallHerdrTarget \} from '\.\/accessHint'\r?\n/m, 'const pickInstallHerdrTarget = (list) => list.find((h) => h.capabilities?.herdr !== "installed") ?? null;\n')
    .replace(/^import \{[^}]+\} from '\.\/sendText'\r?\n/m, 'const MAX_SEND_TEXT = 102400, needsPasteNormalize = () => false, normalizeSendText = (s) => s;\n')
    .replace(/^import \{ resolveInitialAgentSession \} from '\.\.\/paletteLogic'\r?\n/m, 'const resolveInitialAgentSession = (opts) => { const { herdrs = [], initialHostId } = opts ?? {}; if (initialHostId !== undefined) { const m = herdrs.find((s) => s.host_id === initialHostId); return { sid: m ? m.id : "" }; } return { sid: herdrs[0]?.id || "" }; };\n')
    .replace(/^import \{[^}]*\} from '\.\/draftTabPolicy'\r?\n/m, `import { decideDraftComposerEnterAction, getCliDraftCapabilities, hasSubstantialDraftInput, resetHighRiskPermissionOnContextChange, resolveLaunchButtonCopyKey, resolveLaunchIntentRecoveryUi } from 'data:text/javascript;base64,${Buffer.from(ts.transpileModule(readFileSync(fileURLToPath(new URL('../src/terminal/draftTabPolicy.ts', import.meta.url)), 'utf8'), { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } }).outputText).toString('base64')}';\n`)

  const naOut = ts.transpileModule(patchedNewAgent, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
  }).outputText

  const slots = []
  let cursor = 0
  let prevCount = null
  const bump = (kind) => {
    const i = cursor++
    if (prevCount !== null) {
      if (i >= prevCount) throw new Error('Rendered more hooks than during the previous render.')
      if (slots[i].kind !== kind) throw new Error(`Hook order changed at slot ${i}: ${slots[i].kind} -> ${kind}`)
    }
    return i
  }
  globalThis.React = {
    createElement: (type, props, ...children) => ({ type, props: props ?? {}, children }),
    Fragment: Symbol('Fragment'),
  }
  globalThis.__naReact = {
    useState: (init) => {
      const i = bump('useState')
      if (!slots[i]) slots[i] = { kind: 'useState', value: typeof init === 'function' ? init() : init }
      const set = (next) => {
        slots[i].value = typeof next === 'function' ? next(slots[i].value) : next
      }
      return [slots[i].value, set]
    },
    useRef: (init) => {
      const i = bump('useRef')
      if (!slots[i]) slots[i] = { kind: 'useRef', value: { current: init } }
      return slots[i].value
    },
    useMemo: (fn, deps) => {
      const i = bump('useMemo')
      const prev = slots[i]
      if (!prev || !deps || deps.length !== prev.deps.length || deps.some((d, k) => !Object.is(d, prev.deps[k]))) {
        slots[i] = { kind: 'useMemo', deps: deps ?? [], value: fn() }
      }
      return slots[i].value
    },
    useEffect: (_fn, deps) => {
      const i = bump('useEffect')
      slots[i] = { kind: 'useEffect', deps }
    },
  }
  globalThis.__naPolicy = policyMod

  const { NewAgentDialog } = await import(`data:text/javascript;base64,${Buffer.from(naOut).toString('base64')}`)

  const findEl = (node, pred) => {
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

  const renderOnce = (props) => {
    cursor = 0
    const tree = NewAgentDialog(props)
    if (prevCount !== null && cursor !== prevCount) {
      throw new Error(`Rendered fewer hooks than expected (${cursor} vs ${prevCount}).`)
    }
    prevCount = cursor
    return tree
  }

  const otherSess = {
    id: 's-101',
    host_id: 101,
    host_name: '101',
    state: 'running',
    persistence: 'herdr',
    meta: { t: 'herdr', workspaces: [] },
  }
  const props = {
    sessions: [otherSess],
    initialHostId: 999,
    initialHostName: 'empty-host',
    onDone: () => {},
    onClose: () => {},
  }

  // First render: requested host 999 has no session -> renders the "no session on host" dialog.
  const firstTree = renderOnce(props)
  const chooseOtherBtn = findEl(
    firstTree,
    (n) => n.type === 'button' && JSON.stringify(n.children).includes('newAgent.chooseOtherHost'),
  )
  assert.ok(chooseOtherBtn, 'expected "choose other host" button on missing-host branch')

  // Click "choose other host" -> clears hostLock and selects s-101, then re-render.
  chooseOtherBtn.props.onClick()
  const secondTree = renderOnce(props)
  const radioGroup = findEl(secondTree, (n) => n.props?.role === 'radiogroup' && n.props?.className === 'new-agent-kinds')
  assert.ok(radioGroup, 'expected card radiogroup after switching from missing-host branch to available session')
}

// 9. Effort validation, cache staleness, OpenCode prefix grouping, host config matching,
//    and launch parameter resolution.
{
  const p = globalThis.__naPolicy
  assert.equal(p.isValidStartupEffort('claude', 'high'), true)
  assert.equal(p.isValidStartupEffort('codex', 'ultra'), true)
  assert.equal(p.isValidStartupEffort('codex', 'persistent'), true)
  assert.equal(p.isValidStartupEffort('claude', ''), true)
  assert.equal(p.isValidStartupEffort('claude', 'HIGH'), false)
  assert.equal(p.isValidStartupEffort('codex', 'high;id'), false)
  assert.equal(p.isValidStartupEffort('devin', 'high'), false)
  assert.equal(p.isValidStartupEffort('agy', 'none'), true)
  assert.equal(p.isValidStartupEffort('agy', 'high'), true)
  assert.equal(p.isValidStartupEffort('agy', 'xhigh'), true)
  assert.equal(p.isValidStartupEffort('agy', 'ultra'), false)
  assert.equal(p.isValidStartupEffort('opencode', 'high'), false)
  assert.equal(p.isValidStartupMode('agy', ''), true)
  assert.equal(p.isValidStartupMode('agy', 'accept-edits'), true)
  assert.equal(p.isValidStartupMode('agy', 'auto'), true)
  assert.equal(p.isValidStartupMode('agy', 'plan'), true)
  assert.equal(p.isValidStartupMode('agy', 'bypass'), false)
  assert.equal(p.isValidStartupMode('claude', 'auto'), false)
  assert.equal(p.canCreateNewAgentWorktree({ tab: 'new', isSplit: false, isHerdr: false, kind: 'agy' }), true)
  assert.equal(p.canCreateNewAgentWorktree({ tab: 'new', isSplit: false, isHerdr: false, kind: 'opencode' }), false)

  const nowMs = Date.now()
  assert.equal(p.isAgentModelCacheStale({ stale: true }, nowMs), true)
  assert.equal(p.isAgentModelCacheStale({ stale: false }, nowMs), false)
  assert.equal(p.isAgentModelCacheStale({ cached_at: Math.floor((nowMs - 13 * 3600 * 1000) / 1000) }, nowMs), true)
  assert.equal(p.isAgentModelCacheStale({ cached_at: Math.floor((nowMs - 2 * 3600 * 1000) / 1000) }, nowMs), false)

  assert.deepEqual(p.openCodeGroupInfo('opencode-go/kimi-k2.5'), { key: 'opencode-go', title: 'OpenCode Go', shortName: 'kimi-k2.5' })
  assert.deepEqual(p.openCodeGroupInfo('opencode/big-pickle'), { key: 'opencode', title: 'OpenCode Zen', shortName: 'big-pickle' })
  assert.equal(p.openCodeDisplayModelName({ value: 'opencode-go/kimi-k2.5', label: 'opencode-go/kimi-k2.5' }), 'kimi-k2.5')
  assert.equal(p.openCodeDisplayModelName({ value: 'opencode-go/kimi-k2.5', label: 'Kimi K2.5' }), 'Kimi K2.5')

  const claudeChoices = [
    { value: 'opus', label: 'Opus 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'high', value: 'high' }, { level: 'max', value: 'max' }] },
    { value: 'sonnet', label: 'Sonnet 5.5', efforts: [{ level: 'low', value: 'low' }, { level: 'high', value: 'high' }] },
    { value: 'haiku', label: 'Haiku 4.5', efforts: [] },
  ]
  assert.equal(p.matchHostConfigModel(claudeChoices, 'sonnet')?.choice.label, 'Sonnet 5.5')
  assert.equal(p.matchHostConfigModel(claudeChoices, 'claude-sonnet-5-5')?.choice.label, 'Sonnet 5.5')

  // Haiku has no effort -> disabled with 'unsupported'.
  const haikuEff = p.resolveEffortState({ kind: 'claude', modelChoice: 'haiku', isCustom: false, cachedModels: claudeChoices })
  assert.equal(haikuEff.visible, true)
  assert.equal(haikuEff.disabled, true)
  assert.equal(haikuEff.disabledReason, 'unsupported')

  // OpenCode hides effort picker completely.
  const ocEff = p.resolveEffortState({ kind: 'opencode', modelChoice: '', isCustom: false, cachedModels: [] })
  assert.equal(ocEff.visible, false)

  // Custom model: Claude/Codex/Agy show generic efforts; Devin hides effort picker.
  assert.equal(p.resolveEffortState({ kind: 'claude', modelChoice: '__custom__', isCustom: true, cachedModels: [] }).visible, true)
  assert.equal(p.resolveEffortState({ kind: 'codex', modelChoice: '__custom__', isCustom: true, cachedModels: [] }).visible, true)
  assert.equal(p.resolveEffortState({ kind: 'devin', modelChoice: '__custom__', isCustom: true, cachedModels: [] }).visible, false)
  assert.equal(p.resolveEffortState({ kind: 'agy', modelChoice: '__custom__', isCustom: true, cachedModels: [] }).visible, true)

  // Devin host config matching vs unmatched.
  const devinChoices = [
    {
      value: 'swe-2.1-medium',
      label: 'SWE-2.1',
      default_effort: 'medium',
      aliases: ['swe-2.1'],
      efforts: [
        { level: 'low', value: 'swe-2.1-low' },
        { level: 'medium', value: 'swe-2.1-medium' },
        { level: 'high', value: 'swe-2.1-high' },
      ],
    },
  ]
  const dvMatched = p.resolveEffortState({ kind: 'devin', modelChoice: '', isCustom: false, cachedModels: devinChoices, hostModelRaw: 'swe-2.1-medium' })
  assert.equal(dvMatched.visible, true)
  assert.equal(dvMatched.disabled, false)
  assert.equal(dvMatched.defaultEffort, 'medium')
  const dvUnmatched = p.resolveEffortState({ kind: 'devin', modelChoice: '', isCustom: false, cachedModels: devinChoices, hostModelRaw: 'unknown-model' })
  assert.equal(dvUnmatched.visible, true)
  assert.equal(dvUnmatched.disabled, true)
  assert.equal(dvUnmatched.disabledReason, 'unmatched_host')

  // Launch params: Claude/Codex send effort alone when following host config; Devin/Agy map effort to variant slug.
  assert.deepEqual(
    p.resolveNewAgentLaunchParams({ kind: 'claude', modelChoice: '', customModel: '', effortChoice: 'high', isCustom: false, cachedModels: claudeChoices }),
    { model: '', effort: 'high' },
  )
  assert.deepEqual(
    p.resolveNewAgentLaunchParams({ kind: 'codex', modelChoice: '', customModel: '', effortChoice: 'ultra', isCustom: false, cachedModels: [] }),
    { model: '', effort: 'ultra' },
  )
  assert.deepEqual(
    p.resolveNewAgentLaunchParams({ kind: 'devin', modelChoice: '', customModel: '', effortChoice: 'high', isCustom: false, cachedModels: devinChoices, hostModelRaw: 'swe-2.1' }),
    { model: 'swe-2.1-high', effort: '' },
  )
  assert.deepEqual(
    p.resolveNewAgentLaunchParams({ kind: 'devin', modelChoice: 'swe-2.1-medium', customModel: '', effortChoice: 'low', isCustom: false, cachedModels: devinChoices }),
    { model: 'swe-2.1-low', effort: '' },
  )
  assert.deepEqual(
    p.resolveNewAgentLaunchParams({ kind: 'devin', modelChoice: 'swe-2.1-medium', customModel: '', effortChoice: '', isCustom: false, cachedModels: devinChoices }),
    { model: 'swe-2.1-medium', effort: '' },
  )

  // Claude 2.1.348 model/effort resolution rules:
  // - claude-opus-5 must NOT falsely match alias choice 'opus' (Opus 5.5).
  assert.equal(p.matchHostConfigModel(claudeChoices, 'claude-opus-5'), null)
  assert.equal(p.matchHostConfigModel(claudeChoices, 'claude-opus-5-5')?.choice.label, 'Opus 5.5')
  // - Alias mapping with and without [1m], opusplan untouched, full model untouched.
  assert.deepEqual(p.resolveClaudeAliasModel('fable', { fable: 'claude-opus-5-5' }), {
    actualModel: 'claude-opus-5-5',
    mappedByEnv: true,
    envVar: 'ANTHROPIC_DEFAULT_FABLE_MODEL',
    alias: 'fable',
  })
  // A list entry without a name must not take the window down.
  assert.deepEqual(p.resolveClaudeAliasModel(undefined, { opus: 'minimax-m4' }), { actualModel: '', mappedByEnv: false })
  assert.deepEqual(p.resolveClaudeAliasModel('opus[1m]', { opus: 'minimax-m4' }), {
    actualModel: 'minimax-m4[1m]',
    mappedByEnv: true,
    envVar: 'ANTHROPIC_DEFAULT_OPUS_MODEL',
    alias: 'opus',
  })
  assert.deepEqual(p.resolveClaudeAliasModel('opusplan', { opus: 'gpt-6.3-astra' }), {
    actualModel: 'opusplan',
    mappedByEnv: false,
  })
  assert.deepEqual(p.resolveClaudeAliasModel('claude-fable-5-2', { fable: 'claude-opus-5-5' }), {
    actualModel: 'claude-fable-5-2',
    mappedByEnv: false,
  })
  // - Effort resolution for picked Claude models follows:
  //   CLAUDE_CODE_EFFORT_LEVEL > pre-alias modelSettings > post-mapping modelSettings > 5.5/Fable 5.2 medium (model default) > top-level effortLevel.
  const claudeChoicesWithFable = [
    { value: 'fable', label: 'Fable', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'max', value: 'max' }] },
    ...claudeChoices,
  ]
  const pickedFableMappedToGpt = p.resolveEffortState({
    kind: 'claude',
    modelChoice: 'fable',
    isCustom: false,
    cachedModels: claudeChoicesWithFable,
    hostLaunchInfo: {
      top_effort: 'high',
      alias_models: { fable: 'gpt-6.3-astra' },
    },
  })
  assert.equal(pickedFableMappedToGpt.defaultEffort, 'high')
  assert.equal(pickedFableMappedToGpt.defaultOrigin, 'host')

  const pickedFableDefaultMedium = p.resolveEffortState({
    kind: 'claude',
    modelChoice: 'fable',
    isCustom: false,
    cachedModels: claudeChoicesWithFable,
    hostLaunchInfo: {
      top_effort: 'high',
    },
  })
  assert.equal(pickedFableDefaultMedium.defaultEffort, 'medium')
  assert.equal(pickedFableDefaultMedium.defaultOrigin, 'model')

  const pickedFableModelSettingsAliasBeatsActual = p.resolveEffortState({
    kind: 'claude',
    modelChoice: 'fable',
    isCustom: false,
    cachedModels: claudeChoicesWithFable,
    hostLaunchInfo: {
      alias_models: { fable: 'claude-opus-5-5' },
      model_efforts: { fable: 'low', 'claude-opus-5-5': 'max' },
    },
  })
  assert.equal(pickedFableModelSettingsAliasBeatsActual.defaultEffort, 'low')
  assert.equal(pickedFableModelSettingsAliasBeatsActual.defaultOrigin, 'host')

  const pickedFableEnvEffortWins = p.resolveEffortState({
    kind: 'claude',
    modelChoice: 'fable',
    isCustom: false,
    cachedModels: claudeChoicesWithFable,
    hostLaunchInfo: {
      effort: 'max',
      effort_source: 'env',
      effort_env: 'CLAUDE_CODE_EFFORT_LEVEL',
      model_efforts: { fable: 'low' },
    },
  })
  assert.equal(pickedFableEnvEffortWins.defaultEffort, 'max')
  assert.equal(pickedFableEnvEffortWins.defaultOrigin, 'env')
  assert.equal(pickedFableEnvEffortWins.defaultEnvVar, 'CLAUDE_CODE_EFFORT_LEVEL')

  // Launch params NEVER substitute mapped model names.
  assert.deepEqual(
    p.resolveNewAgentLaunchParams({ kind: 'claude', modelChoice: 'fable', customModel: '', effortChoice: '', isCustom: false, cachedModels: claudeChoicesWithFable }),
    { model: 'fable', effort: '' },
  )
}

// 10. Part B: mergePreflightAgents keeps last known set while live check is pending,
//     preserves keepKinds (initialKind / user-picked), opens up on failure/timeout,
//     and updates when live answer differs.
{
  const p = globalThis.__naPolicy
  const nowSec = Math.floor(Date.now() / 1000)
  const staleAt = nowSec - 600
  const cached = { claude: 'installed', codex: 'installed', devin: 'missing', opencode: 'missing', agy: 'missing' }

  // Pending live check with stale cache -> keeps stale 'missing' hidden (no 5 -> 2 jump)
  const pending = p.mergePreflightAgents(cached, null, staleAt, nowSec, { preflightPending: true })
  assert.deepEqual(p.resolveHostAgentKinds(pending).kinds, ['claude', 'codex'])

  // Pending live check with keepKinds (e.g. initialKind='opencode' or user-picked) -> keeps opencode selectable as 'unknown'
  const pendingKeep = p.mergePreflightAgents(cached, null, staleAt, nowSec, {
    preflightPending: true,
    keepKinds: ['opencode'],
  })
  assert.equal(pendingKeep.opencode, 'unknown')
  assert.equal(pendingKeep.devin, 'missing')
  assert.deepEqual(p.resolveHostAgentKinds(pendingKeep).kinds, ['claude', 'codex', 'opencode'])

  // Live check confirms cached state -> identical visible set
  const confirmed = p.mergePreflightAgents(
    cached,
    { dir_ok: true, backend_ok: true, agents: { ...cached }, checked_at: nowSec },
    staleAt,
    nowSec,
    { preflightPending: false },
  )
  assert.deepEqual(p.resolveHostAgentKinds(confirmed).kinds, ['claude', 'codex'])

  // Live check differs (opencode newly installed, codex removed) -> list updates
  const differed = p.mergePreflightAgents(
    cached,
    { dir_ok: true, backend_ok: true, agents: { claude: 'installed', codex: 'missing', devin: 'missing', opencode: 'installed', agy: 'missing' }, checked_at: nowSec },
    staleAt,
    nowSec,
    { preflightPending: false },
  )
  assert.deepEqual(p.resolveHostAgentKinds(differed).kinds, ['claude', 'opencode'])

  // Live check fails / times out -> stale 'missing' turns into 'unknown' so all 5 become selectable
  const failed = p.mergePreflightAgents(
    cached,
    { dir_ok: true, backend_ok: true, preflight_failed: true },
    staleAt,
    nowSec,
    { preflightPending: false },
  )
  assert.deepEqual(p.resolveHostAgentKinds(failed).kinds, ['claude', 'codex', 'devin', 'opencode', 'agy'])

  // No earlier knowledge -> all 5 show
  assert.deepEqual(p.resolveHostAgentKinds(p.mergePreflightAgents(undefined, null, undefined, nowSec, { preflightPending: true })).kinds, [
    'claude',
    'codex',
    'devin',
    'opencode',
    'agy',
  ])
}

// 11. Round 2 findings 7, 8, 9, 3 (unit level):
//     - Finding 7: best alias -> claude-opus-5-5 (medium) and honors ANTHROPIC_DEFAULT_OPUS_MODEL
//     - Finding 8: CLAUDE_CODE_EFFORT_LEVEL=auto|unset, max_effort cap, Opus/Sonnet 4.6 xhigh downgrade
//     - Finding 9: exact claude-haiku-5-5 never inherits "no levels" from fallback haiku without efforts;
//       missing efforts means unknown (enabled), only explicit efforts: [] means unsupported
//     - Finding 3: normalizeLaunchInfoResponse turns null/empty/malformed into preflight_failed
{
  const p = globalThis.__naPolicy

  // Finding 7: best alias resolved via host alias_targets
  const bestRes = p.resolveClaudeAliasModel('best', {}, { best: 'claude-opus-5-5', opus: 'claude-opus-5-5' })
  assert.equal(bestRes.actualModel, 'claude-opus-5-5')
  const bestEff = p.resolveClaudeEffortForModel('best', { alias_targets: { best: 'claude-opus-5-5', opus: 'claude-opus-5-5' } })
  assert.equal(bestEff.effort, 'medium')
  const bestMapped = p.resolveClaudeAliasModel('best', { opus: 'claude-opus-4-7' }, { best: 'claude-opus-4-7', opus: 'claude-opus-4-7' })
  assert.equal(bestMapped.actualModel, 'claude-opus-4-7')
  assert.equal(bestMapped.mappedByEnv, true)
  assert.equal(bestMapped.envVar, 'ANTHROPIC_DEFAULT_OPUS_MODEL')
  assert.equal(
    p.resolveClaudeEffortForModel('best', {
      alias_models: { opus: 'claude-opus-4-7' },
      alias_targets: { best: 'claude-opus-4-7', opus: 'claude-opus-4-7' },
    }).effort,
    'xhigh',
  )

  // Finding 8: auto/unset, max_effort, Opus 4.6 xhigh downgrade
  const autoEff = p.resolveClaudeEffortForModel('claude-opus-5-5', {
    effort_env: 'CLAUDE_CODE_EFFORT_LEVEL',
    effort_unset: true,
    model_efforts: { 'claude-opus-5-5': 'high' },
    project_effort: 'high',
  })
  assert.equal(autoEff.effort, undefined)
  const cappedEff = p.resolveClaudeEffortForModel('claude-opus-5-5', {
    max_effort: 'low',
    model_efforts: { 'claude-opus-5-5': 'high' },
  })
  assert.equal(cappedEff.effort, 'low')
  const opus46Eff = p.resolveClaudeEffortForModel('claude-opus-4-6', {
    effort: 'xhigh',
    effort_env: 'CLAUDE_CODE_EFFORT_LEVEL',
    effort_source: 'env',
  })
  assert.equal(opus46Eff.effort, 'high')

  // Finding 9: claude-haiku-5-5 with fallback haiku entry missing efforts MUST be enabled with 5 levels, medium default
  const fallbackClaude = [
    { value: 'opus', label: 'Opus', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'xhigh', value: 'xhigh' }, { level: 'max', value: 'max' }] },
    { value: 'sonnet', label: 'Sonnet', efforts: [{ level: 'low', value: 'low' }, { level: 'medium', value: 'medium' }, { level: 'high', value: 'high' }, { level: 'xhigh', value: 'xhigh' }, { level: 'max', value: 'max' }] },
    { value: 'haiku', label: 'Haiku' },
  ]
  const haiku55Host = p.resolveEffortState({
    kind: 'claude',
    modelChoice: '',
    isCustom: false,
    cachedModels: fallbackClaude,
    hostModelRaw: 'claude-haiku-5-5',
    hostLaunchInfo: { model: 'claude-haiku-5-5', effort: 'medium', source: 'env', effort_source: 'model' },
  })
  assert.equal(haiku55Host.disabled, false, 'claude-haiku-5-5 must NOT be disabled by fallback haiku without efforts')
  assert.equal(haiku55Host.efforts.length, 5)
  assert.equal(haiku55Host.defaultEffort, 'medium')

  // Missing efforts on bare haiku alias = unknown (enabled), explicit efforts: [] = unsupported (disabled)
  const bareHaikuUnknown = p.resolveEffortState({
    kind: 'claude',
    modelChoice: 'haiku',
    isCustom: false,
    cachedModels: fallbackClaude,
  })
  assert.equal(bareHaikuUnknown.disabled, false, 'missing efforts means unknown, not unsupported')
  const explicitNone = p.resolveEffortState({
    kind: 'claude',
    modelChoice: 'claude-haiku-4-5',
    isCustom: false,
    cachedModels: [{ value: 'claude-haiku-4-5', label: 'Haiku 4.5', efforts: [] }],
  })
  assert.equal(explicitNone.disabled, true)
  assert.equal(explicitNone.disabledReason, 'unsupported')

  // Codex: missing efforts = unknown (generic levels), explicit efforts: [] = unsupported
  const codexUnknown = p.resolveEffortState({
    kind: 'codex',
    modelChoice: 'gpt-6',
    isCustom: false,
    cachedModels: [{ value: 'gpt-6', label: 'GPT-6' }],
  })
  assert.equal(codexUnknown.disabled, false)
  assert.ok(codexUnknown.efforts.length > 0)
  const codexNone = p.resolveEffortState({
    kind: 'codex',
    modelChoice: 'gpt-no-effort',
    isCustom: false,
    cachedModels: [{ value: 'gpt-no-effort', label: 'GPT No Effort', efforts: [] }],
  })
  assert.equal(codexNone.disabled, true)
  assert.equal(codexNone.disabledReason, 'unsupported')

  // Finding 3: normalizeLaunchInfoResponse
  for (const bad of [null, undefined, '', {}, [], { preflight: null }, { preflight: {} }]) {
    const norm = p.normalizeLaunchInfoResponse(bad)
    assert.equal(norm.preflight?.preflight_failed, true, `expected preflight_failed for ${JSON.stringify(bad)}`)
  }
}

// 19. Round 3: one place decides (host alias_targets + raw effort, page looks up and lowers)
//     Runs internal/web/testdata/claude_launch_matrix.json through BOTH the real host Python
//     script (agentConfigReadPy) AND newAgentPolicy.ts so both sides agree on one table.
{
  const p = policyMod
  const goMetaPath = fileURLToPath(new URL('../../internal/web/agent_launch_meta.go', import.meta.url))
  const goMetaSrc = readFileSync(goMetaPath, 'utf8')
  const pyStart = goMetaSrc.indexOf('const agentConfigReadPy = `')
  assert.ok(pyStart >= 0, 'could not locate agentConfigReadPy in agent_launch_meta.go')
  const pyBodyStart = pyStart + 'const agentConfigReadPy = `'.length
  const pyEnd = goMetaSrc.indexOf('`', pyBodyStart)
  assert.ok(pyEnd > pyBodyStart, 'unterminated agentConfigReadPy')
  const pySrc = goMetaSrc.slice(pyBodyStart, pyEnd)

  const matrixPath = fileURLToPath(new URL('../../internal/web/testdata/claude_launch_matrix.json', import.meta.url))
  const matrix = JSON.parse(readFileSync(matrixPath, 'utf8'))
  assert.ok(Array.isArray(matrix) && matrix.length >= 15, 'expected non-empty claude_launch_matrix.json')

  const fallbackChoices = [
    { value: 'opus', label: 'Opus 5.5' },
    { value: 'sonnet', label: 'Sonnet 5.5' },
    { value: 'haiku', label: 'Haiku' },
    { value: 'fable', label: 'Fable 5.2' },
    { value: 'opus[1m]', label: 'Opus 5.5 (1M)' },
  ]

  const parsePyOutputToLaunchInfo = (out, nonce) => {
    const kv = {}
    const prefix = `${nonce} `
    for (const rawLine of out.split('\n')) {
      const line = rawLine.replace(/\r$/, '')
      if (!line.startsWith(prefix)) continue
      const rest = line.slice(prefix.length)
      const eq = rest.indexOf('=')
      if (eq < 0) continue
      kv[rest.slice(0, eq)] = rest.slice(eq + 1)
    }
    const info = {}
    if (kv.model_claude) info.model = kv.model_claude
    if (kv.effort_claude) info.effort = kv.effort_claude
    if (kv.src_claude) info.source = kv.src_claude
    if (kv.model_env_claude) info.model_env = kv.model_env_claude
    if (kv.effort_src_claude) info.effort_source = kv.effort_src_claude
    if (kv.effort_env_claude) info.effort_env = kv.effort_env_claude
    if (kv.effort_unset_claude === '1') info.effort_unset = true
    if (kv.max_effort_claude) info.max_effort = kv.max_effort_claude
    if (kv.top_effort_claude) info.top_effort = kv.top_effort_claude
    if (kv.proj_effort_claude) info.project_effort = kv.proj_effort_claude
    const aliasModels = {}
    for (const ak of ['fable', 'opus', 'sonnet', 'haiku']) {
      if (kv[`alias_claude_${ak}`]) aliasModels[ak] = kv[`alias_claude_${ak}`]
    }
    if (Object.keys(aliasModels).length > 0) info.alias_models = aliasModels
    const aliasTargets = {}
    for (const ak of ['default', 'best', 'opus', 'sonnet', 'haiku', 'fable']) {
      if (kv[`alias_target_claude_${ak}`]) aliasTargets[ak] = kv[`alias_target_claude_${ak}`]
    }
    if (Object.keys(aliasTargets).length > 0) info.alias_targets = aliasTargets
    const modelEfforts = {}
    for (const [k, v] of Object.entries(kv)) {
      if (!k.startsWith('ms_claude_')) continue
      const sp = v.indexOf(' ')
      if (sp > 0) modelEfforts[v.slice(0, sp).toLowerCase()] = v.slice(sp + 1)
    }
    if (Object.keys(modelEfforts).length > 0) info.model_efforts = modelEfforts
    return info
  }

  for (const tc of matrix) {
    const tmp = mkdtempSync(path.join(os.tmpdir(), 'corral-r3-matrix-'))
    try {
      const home = path.join(tmp, 'home')
      const proj = path.join(tmp, 'proj')
      const managed = path.join(tmp, 'managed')
      mkdirSync(home, { recursive: true })
      mkdirSync(proj, { recursive: true })
      mkdirSync(managed, { recursive: true })
      if (tc.version) {
        const verDir = path.join(home, '.local', 'share', 'claude', 'versions')
        const binDir = path.join(home, '.local', 'bin')
        mkdirSync(verDir, { recursive: true })
        mkdirSync(binDir, { recursive: true })
        const verBin = path.join(verDir, tc.version)
        writeFileSync(verBin, '#!/bin/sh\n', { mode: 0o755 })
        symlinkSync(verBin, path.join(binDir, 'claude'))
      }
      if (tc.user_settings) {
        mkdirSync(path.join(home, '.claude'), { recursive: true })
        writeFileSync(path.join(home, '.claude', 'settings.json'), JSON.stringify(tc.user_settings))
      }
      if (tc.project_settings) {
        mkdirSync(path.join(proj, '.claude'), { recursive: true })
        writeFileSync(path.join(proj, '.claude', 'settings.json'), JSON.stringify(tc.project_settings))
      }
      if (tc.managed_settings) {
        writeFileSync(path.join(managed, 'managed-settings.json'), JSON.stringify(tc.managed_settings))
      }
      if (tc.org_default_cache !== undefined) {
        writeFileSync(path.join(home, '.claude.json'), JSON.stringify({ orgModelDefaultCache: tc.org_default_cache }))
      }
      const env = {
        PATH: `${path.join(home, '.local', 'bin')}:/usr/bin:/bin`,
        HOME: home,
        ...(tc.provider === 'foundry' ? { CLAUDE_CODE_USE_FOUNDRY: '1' } : {}),
        ...(tc.env || {}),
      }
      const nonce = 'r3mat'
      const patchedPy = pySrc.replace("CLAUDE_MANAGED_DIR = '/etc/claude-code'", `CLAUDE_MANAGED_DIR = ${JSON.stringify(managed)}`)
      const stdout = execFileSync('python3', ['-I', '-c', patchedPy, nonce, proj], { env, encoding: 'utf8' })
      const hostInfo = parsePyOutputToLaunchInfo(stdout, nonce)

      // Check host expectations
      assert.equal(hostInfo.model || '', tc.want_host.model, `${tc.name}: host.model`)
      assert.equal(hostInfo.effort || '', tc.want_host.effort, `${tc.name}: host.effort (raw)`)
      if (tc.want_host.alias_targets) {
        assert.ok(hostInfo.alias_targets, `${tc.name}: host must emit alias_targets`)
        for (const [ak, wantTarget] of Object.entries(tc.want_host.alias_targets)) {
          assert.equal(hostInfo.alias_targets[ak], wantTarget, `${tc.name}: host.alias_targets[${ak}]`)
        }
      }

      // Feed host output directly into page policy functions
      const pick = tc.pick || { mode: 'default' }
      const isCustom = pick.mode === 'custom'
      const modelChoice = pick.mode === 'list' ? pick.value : ''
      const customModelRaw = isCustom ? pick.value : ''
      const rawTarget = isCustom ? customModelRaw : modelChoice || hostInfo.model || ''
      const aliasRes = rawTarget
        ? p.resolveClaudeAliasModel(rawTarget, hostInfo.alias_models, hostInfo.alias_targets)
        : { actualModel: '', mappedByEnv: false }
      assert.equal(aliasRes.actualModel || '', tc.want_page.actual_model, `${tc.name}: page.actual_model`)
      if (tc.want_page.unknown !== undefined) {
        assert.equal(Boolean(aliasRes.unknown), tc.want_page.unknown, `${tc.name}: page.unknown`)
      }

      const effState = p.resolveEffortState({
        kind: 'claude',
        modelChoice,
        isCustom,
        cachedModels: fallbackChoices,
        hostModelRaw: hostInfo.model || '',
        hostEffortRaw: hostInfo.effort || '',
        hostLaunchInfo: hostInfo,
        customModelRaw,
      })
      assert.equal(effState.disabled, tc.want_page.disabled, `${tc.name}: page.disabled`)
      if (tc.want_page.disabled_reason) {
        assert.equal(effState.disabledReason, tc.want_page.disabled_reason, `${tc.name}: page.disabledReason`)
      }
      assert.equal(effState.efforts.length, tc.want_page.effort_count, `${tc.name}: page.effort_count`)
      assert.equal(effState.defaultEffort || '', tc.want_page.effort, `${tc.name}: page.effort`)
      if (tc.want_page.origin !== undefined) {
        assert.equal(effState.defaultOrigin || '', tc.want_page.origin, `${tc.name}: page.origin`)
      }
      if (tc.want_page.follow_host_fallback !== undefined) {
        assert.equal(Boolean(effState.followHostFallback), tc.want_page.follow_host_fallback, `${tc.name}: page.followHostFallback`)
      }
    } finally {
      rmSync(tmp, { recursive: true, force: true })
    }
  }

  // Finding 7 (no host answer yet): behaves as before daa75d46 (`best` is NOT unconditionally mapped to Opus 5.5)
  const preHostBest = p.resolveClaudeAliasModel('best', undefined, undefined)
  assert.equal(preHostBest.actualModel, 'best', 'Finding 7: without host answer, best must not be mapped to opus')
  const preHostBestEff = p.resolveEffortState({
    kind: 'claude',
    modelChoice: '',
    isCustom: true,
    cachedModels: [],
    customModelRaw: 'best',
  })
  assert.equal(preHostBestEff.defaultEffort, 'high', 'Finding 7: without host answer, custom best matches pre-daa75d46 (high)')
}

// Smart same-brand icon dedup for closed Split-Chamber Harness + Model pill
{
  assert.equal(policyMod.isSameGlyphAsHarness('claude', 'claude'), true)
  assert.equal(policyMod.isSameGlyphAsHarness('devin', 'devin'), true)
  assert.equal(policyMod.isSameGlyphAsHarness('agy', 'gemini'), false)
  assert.equal(policyMod.isSameGlyphAsHarness('codex', 'openai'), false)

  assert.equal(policyMod.shouldShowDualModelGlyph('claude', 'claude'), false, 'claude+claude must dedup same brand icon')
  assert.equal(policyMod.shouldShowDualModelGlyph('devin', 'devin'), false, 'devin+devin must dedup same brand icon')
  assert.equal(policyMod.shouldShowDualModelGlyph('agy', 'gemini'), true, 'agy+gemini must show dual icons')
  assert.equal(policyMod.shouldShowDualModelGlyph('agy', 'claude'), true, 'agy+claude must show dual icons')
  assert.equal(policyMod.shouldShowDualModelGlyph('codex', 'openai'), true, 'codex+openai must show dual icons')
  assert.equal(policyMod.shouldShowDualModelGlyph('opencode', 'deepseek'), true, 'opencode+deepseek must show dual icons')
  assert.equal(policyMod.shouldShowDualModelGlyph('claude', 'zhipu'), true, 'claude+zhipu must show dual icons')
  assert.equal(policyMod.shouldShowDualModelGlyph('claude', undefined), false, 'unresolved default model must omit icon')
  assert.equal(policyMod.shouldShowDualModelGlyph('agy', ''), false, 'empty family must omit icon')
}

console.log('new agent policy tests: ok')
