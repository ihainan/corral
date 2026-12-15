import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(rel) {
  const src = readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
  const js = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      isolatedModules: true,
    },
  }).outputText
  return import('data:text/javascript;base64,' + Buffer.from(js).toString('base64'))
}

const policy = await loadTs('../src/terminal/quickNewPolicy.ts')

// 1. Shortcut decision tests (Alt+N / ⌥N default, standalone Ctrl+N / ⌘N bonus, terminal priority)
{
  const baseCtx = {
    modalOpen: false,
    mac: false,
    standalone: false,
    inTextField: false,
    inTerminal: false,
    keysFirst: 'terminal',
  }

  // Normal tab on Linux/Windows: Alt+N opens; Ctrl+N is ignored (browser-reserved)
  assert.deepEqual(
    policy.decideQuickNewKey({ key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false }, baseCtx),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: 'Alt+N' },
  )
  assert.deepEqual(
    policy.decideQuickNewKey({ key: 'n', code: 'KeyN', altKey: false, ctrlKey: true, metaKey: false, shiftKey: false }, baseCtx),
    { action: 'ignore' },
  )

  // Normal tab on macOS: Option+N (even when e.key === 'Dead' / '˜') opens via e.code === 'KeyN'
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'Dead', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, mac: true },
    ),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: '⌥N' },
  )
  // macOS inside a regular text input: Option+N is dead-key tilde (ñ), must NOT hijack
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'Dead', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, mac: true, inTextField: true },
    ),
    { action: 'ignore' },
  )

  // AltGr (Ctrl+Alt+N) on Windows must NOT hijack
  assert.deepEqual(
    policy.decideQuickNewKey({ key: 'ń', code: 'KeyN', altKey: true, ctrlKey: true, metaKey: false, shiftKey: false }, baseCtx),
    { action: 'ignore' },
  )

  // Focused terminal with keysFirst='terminal': Alt+N passes to terminal
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, inTerminal: true, keysFirst: 'terminal' },
    ),
    { action: 'ignore' },
  )
  // Focused terminal with keysFirst='corral': Alt+N opens and triggers takenFromTerminal toast
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, inTerminal: true, keysFirst: 'corral' },
    ),
    { action: 'open', notifyTakenFromTerminal: true, shortcutLabel: 'Alt+N' },
  )

  // Standalone PWA mode: Ctrl+N (Win/Linux) and ⌘N (Mac) also work, respecting terminal Ctrl+N
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'n', code: 'KeyN', altKey: false, ctrlKey: true, metaKey: false, shiftKey: false },
      { ...baseCtx, standalone: true },
    ),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: 'Ctrl+N' },
  )
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'n', code: 'KeyN', altKey: false, ctrlKey: true, metaKey: false, shiftKey: false },
      { ...baseCtx, standalone: true, inTerminal: true, keysFirst: 'terminal' },
    ),
    { action: 'ignore' },
  )
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'n', code: 'KeyN', altKey: false, ctrlKey: false, metaKey: true, shiftKey: false },
      { ...baseCtx, mac: true, standalone: true, inTerminal: true, keysFirst: 'terminal' },
    ),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: '⌘N' },
  )

  // Modal already open or IME composing: ignored
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, modalOpen: true },
    ),
    { action: 'ignore' },
  )
  assert.deepEqual(
    policy.decideQuickNewKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false, isComposing: true },
      baseCtx,
    ),
    { action: 'ignore' },
  )
}

// 2. Recent (host, dir) targets & stable-key switching
{
  const mem = new Map()
  const store = {
    get: (k) => mem.get(k) ?? null,
    set: (k, v) => mem.set(k, v),
  }
  policy.recordQuickNewTarget(store, { hostId: 1, hostName: 'dev-box', dir: '~/api/' }, 1000)
  policy.recordQuickNewTarget(store, { hostId: 2, hostName: 'gpu-01', dir: '/srv/ml' }, 2000)
  policy.recordQuickNewTarget(store, { hostId: 1, hostName: 'dev-box', dir: '~/api' }, 3000) // deduped and moved to front

  const stored = policy.readRecentQuickNewTargets(store)
  assert.equal(stored.length, 2)
  assert.equal(stored[0].hostId, 1)
  assert.equal(stored[0].dir, '~/api')
  assert.equal(stored[1].hostId, 2)
  assert.equal(stored[1].dir, '/srv/ml')

  const targets = policy.buildQuickNewTargets({
    current: { hostId: 2, hostName: 'gpu-01', dir: '~/train', sessionId: 's2' },
    hosts: [
      { id: 1, name: 'dev-box-renamed' },
      { id: 2, name: 'gpu-01' },
      { id: 3, name: 'fresh-host' },
    ],
    sessions: [
      { id: 's1', host_id: 1, host_name: 'dev-box-renamed', persistence: 'herdr', meta: { t: 'herdr', lost: false } },
      { id: 's2', host_id: 2, host_name: 'gpu-01', persistence: 'tmux' },
    ],
    store,
  })
  // Order: current first, then recent (with updated hostName), then remaining hosts
  assert.equal(targets.length, 4)
  assert.equal(targets[0].hostId, 2)
  assert.equal(targets[0].dir, '~/train')
  assert.equal(targets[1].hostId, 1)
  assert.equal(targets[1].hostName, 'dev-box-renamed')
  assert.equal(targets[1].dir, '~/api')
  assert.equal(targets[2].hostId, 2)
  assert.equal(targets[2].dir, '/srv/ml')
  assert.equal(targets[3].hostId, 3)
  assert.equal(targets[3].dir, '~/')

  // Wrap-around target stepping
  const next = policy.stepQuickNewTarget(targets, targets[0].key, 1)
  assert.equal(next.key, targets[1].key)
  const prev = policy.stepQuickNewTarget(targets, targets[0].key, -1)
  assert.equal(prev.key, targets[3].key)
}

// 3. Item list, model formatting (never "Default"), and stable-ID selection
{
  const items = policy.buildQuickNewItems({
    hostAgents: { claude: 'installed', codex: 'missing', devin: 'installed', opencode: 'missing', agy: 'installed' },
    models: {
      claude: { model: 'claude-opus-5-5', effort: 'high', source: 'config' },
      codex: { model: 'gpt-6.3-astra', effort: 'high', source: 'config' }, // must not show on missing agent
      devin: { model: 'default', effort: 'default', source: 'config' },
    },
  })
  assert.equal(items.length, 6)
  assert.deepEqual(
    items.map((x) => [x.id, x.digit, x.installed]),
    [
      ['claude', 1, true],
      ['codex', 2, false],
      ['devin', 3, true],
      ['opencode', 4, false],
      ['agy', 5, true],
      ['terminal', 6, true],
    ],
  )
  assert.equal(items[0].model, 'claude-opus-5-5')
  assert.equal(items[1].model, undefined)
  assert.equal(policy.formatQuickNewModel('claude-opus-5-5', 'high', (e) => (e === 'high' ? '高' : e)), 'claude-opus-5-5 · 高')
  assert.equal(policy.formatQuickNewModel('default', 'high'), '')
  assert.equal(policy.formatQuickNewModel('auto', 'medium'), '')

  // Initial selection skips missing last-used kind
  assert.equal(policy.pickInitialQuickNewItem(items, 'codex'), 'claude')
  assert.equal(policy.pickInitialQuickNewItem(items, 'agy'), 'agy')
  assert.equal(policy.stepQuickNewItem(items, 'claude', -1), 'terminal')
  assert.equal(policy.stepQuickNewItem(items, 'terminal', 1), 'claude')
}

// 4. Contract checks across wired source files
{
  const storageSrc = readFileSync(fileURLToPath(new URL('../src/storage.ts', import.meta.url)), 'utf8')
  assert.match(storageSrc, /'corral\.quickNewTargets\.v1'/)
  assert.match(storageSrc, /'corral\.newAgentDirsByHost'/)

  const paletteSrc = readFileSync(fileURLToPath(new URL('../src/palette.tsx', import.meta.url)), 'utf8')
  assert.match(paletteSrc, /key:\s*'c new'[\s\S]*?shortcut:\s*QUICK_NEW_KEY/)

  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  assert.match(settingsSrc, /settings\.general\.scNewAgent/)

  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.match(convoSrc, /pageKeys\.newAgent/)

  const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
  assert.match(newAgentSrc, /agent-launch-info/)
  assert.match(newAgentSrc, /initialDir/)
  assert.match(newAgentSrc, /initialKind/)

  const overlaySrc = readFileSync(fileURLToPath(new URL('../src/terminal/QuickNewOverlay.tsx', import.meta.url)), 'utf8')
  assert.match(overlaySrc, /<AgentGlyph\s+program=\{item\.id\}/)
  assert.match(overlaySrc, /<SquareTerminal\b/)
  assert.match(overlaySrc, /quickNew\.dirBlockedHintSwitch/)
  assert.match(overlaySrc, /quickNew\.dirBlockedHintMore/)
  assert.match(overlaySrc, /is-blocked/)
  assert.match(overlaySrc, /initialFocus='\[role="listbox"\]'/)

  const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.match(appCss, /\.quick-new-list:focus-visible\s*\{[^}]*box-shadow:\s*none/)
  assert.match(appCss, /\.quick-new-row\.is-uninstalled\s+\.quick-new-ic\s*\{[^}]*grayscale\(1\)/)
  assert.match(appCss, /\.quick-new-row\.is-blocked\s+\.quick-new-ic\s*\{[^}]*grayscale\(1\)/)
}

// 5. Missing-directory blocking & backend dir error classification
{
  const preDirMissing = { dir_ok: false, dir_error: 'not_found', backend_ok: true }
  const preBackendDown = { dir_ok: true, backend_ok: false, backend_error: 'herdr_unavailable' }
  const preFailed = { dir_ok: false, dir_error: 'not_found', backend_ok: false, preflight_failed: true }
  const installedAgent = { id: 'claude', isAgent: true, installed: true }
  const missingAgent = { id: 'devin', isAgent: true, installed: false }
  const terminalItem = { id: 'terminal', isAgent: false, installed: true }

  assert.equal(policy.isQuickNewDirBlocked(preDirMissing), true)
  assert.equal(policy.isQuickNewDirBlocked(preFailed), false)
  assert.equal(policy.isQuickNewDirBlocked(null), false)

  // Missing dir blocks installed agents and terminal, but leaves uninstalled agent expandable
  assert.equal(policy.isQuickNewRowBlocked(installedAgent, preDirMissing, false), true)
  assert.equal(policy.isQuickNewRowBlocked(terminalItem, preDirMissing, false), true)
  assert.equal(policy.isQuickNewRowBlocked(missingAgent, preDirMissing, false), false)

  // Preflight failure never blocks launching
  assert.equal(policy.isQuickNewRowBlocked(installedAgent, preFailed, false), false)
  assert.equal(policy.isQuickNewRowBlocked(terminalItem, preFailed, false), false)

  // Unavailable agent backend blocks agents but not terminal
  assert.equal(policy.isQuickNewRowBlocked(installedAgent, preBackendDown, false), true)
  assert.equal(policy.isQuickNewRowBlocked(terminalItem, preBackendDown, false), false)

  // Backend missing-dir failure also blocks rows until target switches
  assert.equal(policy.isQuickNewRowBlocked(installedAgent, { dir_ok: true, backend_ok: true }, true), true)

  // Backend error classification
  assert.equal(policy.classifyLaunchDirError({ code: 'bad_folder', message: 'no such folder', extra: { reason: 'not_found' } }), 'not_found')
  assert.equal(policy.classifyLaunchDirError({ code: 'bad_folder', message: 'not a directory', extra: { reason: 'not_dir' } }), 'not_dir')
  assert.equal(policy.classifyLaunchDirError({ code: 'bad_folder', message: 'a folder\'s full path (or one under ~/) is required', extra: { reason: 'format' } }), 'bad_format')
  assert.equal(policy.classifyLaunchDirError({ code: 'start_failed', message: 'cd: /work/api: No such file or directory' }), 'not_found')
  assert.equal(policy.classifyLaunchDirError({ code: 'start_failed', message: 'chdir /work/file: not a directory' }), 'not_dir')
  assert.equal(policy.classifyLaunchDirError({ code: 'start_failed', message: 'claude exited with status 1' }), null)
}

console.log('alma3 quick-new unit tests: ok')
