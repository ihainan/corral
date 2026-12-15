import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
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

const policy = await loadTs('../src/terminal/newAgentPolicy.ts')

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
    policy.decideNewAgentKey({ key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false }, baseCtx),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: 'Alt+N' },
  )
  assert.deepEqual(
    policy.decideNewAgentKey({ key: 'n', code: 'KeyN', altKey: false, ctrlKey: true, metaKey: false, shiftKey: false }, baseCtx),
    { action: 'ignore' },
  )

  // Normal tab on macOS: Option+N (even when e.key === 'Dead' / '˜') opens via e.code === 'KeyN'
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'Dead', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, mac: true },
    ),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: '⌥N' },
  )
  // macOS inside a regular text input: Option+N is dead-key tilde (ñ), must NOT hijack
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'Dead', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, mac: true, inTextField: true },
    ),
    { action: 'ignore' },
  )

  // AltGr (Ctrl+Alt+N) on Windows must NOT hijack
  assert.deepEqual(
    policy.decideNewAgentKey({ key: 'ń', code: 'KeyN', altKey: true, ctrlKey: true, metaKey: false, shiftKey: false }, baseCtx),
    { action: 'ignore' },
  )

  // Focused terminal with keysFirst='terminal': Alt+N passes to terminal
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, inTerminal: true, keysFirst: 'terminal' },
    ),
    { action: 'ignore' },
  )
  // Focused terminal with keysFirst='corral': Alt+N opens and triggers takenFromTerminal toast
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, inTerminal: true, keysFirst: 'corral' },
    ),
    { action: 'open', notifyTakenFromTerminal: true, shortcutLabel: 'Alt+N' },
  )

  // Standalone PWA mode: Ctrl+N (Win/Linux) and ⌘N (Mac) also work, respecting terminal Ctrl+N
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'n', code: 'KeyN', altKey: false, ctrlKey: true, metaKey: false, shiftKey: false },
      { ...baseCtx, standalone: true },
    ),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: 'Ctrl+N' },
  )
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'n', code: 'KeyN', altKey: false, ctrlKey: true, metaKey: false, shiftKey: false },
      { ...baseCtx, standalone: true, inTerminal: true, keysFirst: 'terminal' },
    ),
    { action: 'ignore' },
  )
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'n', code: 'KeyN', altKey: false, ctrlKey: false, metaKey: true, shiftKey: false },
      { ...baseCtx, mac: true, standalone: true, inTerminal: true, keysFirst: 'terminal' },
    ),
    { action: 'open', notifyTakenFromTerminal: false, shortcutLabel: '⌘N' },
  )

  // Modal already open or IME composing: ignored
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false },
      { ...baseCtx, modalOpen: true },
    ),
    { action: 'ignore' },
  )
  assert.deepEqual(
    policy.decideNewAgentKey(
      { key: 'n', code: 'KeyN', altKey: true, ctrlKey: false, metaKey: false, shiftKey: false, isComposing: true },
      baseCtx,
    ),
    { action: 'ignore' },
  )
}

// 2. Model formatting (never "Default") & home-dir display / deduplication
{
  assert.equal(policy.formatLaunchModel('claude-opus-5-5', 'high', (e) => (e === 'high' ? '高' : e)), 'claude-opus-5-5 · 高')
  assert.deepEqual(policy.formatLaunchModelParts('sonnet', 'high', (e) => (e === 'high' ? 'High' : e)), { model: 'sonnet', effort: 'High' })
  assert.equal(policy.formatLaunchModel('default', 'high'), '')
  assert.equal(policy.formatLaunchModel('auto', 'medium'), '')
  assert.equal(policy.formatLaunchModelParts('default', 'high'), null)

  assert.equal(policy.formatDisplayDir('/home/alice/projects/web', 'alice'), '~/projects/web')
  assert.equal(policy.formatDisplayDir('/home/alice', 'alice'), '~/')
  assert.equal(policy.formatDisplayDir('/Users/alice/projects/web', 'alice'), '~/projects/web')
  assert.equal(policy.formatDisplayDir('/root/app', 'root'), '~/app')
  // Different user or unknown username must NOT rewrite to ~/
  assert.equal(policy.formatDisplayDir('/home/bob/projects/web', 'alice'), '/home/bob/projects/web')
  assert.equal(policy.formatDisplayDir('/home/alice/projects/web', undefined), '/home/alice/projects/web')
  assert.equal(policy.formatDisplayDir('/srv/corral', 'alice'), '/srv/corral')

  // dedupeHostDirs must NOT merge ~/api with /home/alice/api (real $HOME is unknown),
  // only exact normalized duplicates like trailing slashes.
  assert.deepEqual(
    policy.dedupeHostDirs(['/home/alice/api', '/home/alice/api/', '~/api', '~/api/', '/srv/work']),
    ['/home/alice/api', '~/api', '/srv/work'],
  )
  // Item 9 & Round 3 Item 5: owned last-used folder on host goes before running
  // agent's folder; legacy global corral.newAgentDirs never overrides another
  // host's default folder and stays at the end of the recent menu.
  {
    const mem = new Map()
    const store = { get: (k) => mem.get(k) ?? null, set: (k, v) => mem.set(k, v) }
    policy.writeRecentDirForHost(store, 7, '/srv/last-used')
    const sess = {
      id: 's7',
      host_id: 7,
      persistence: 'herdr',
      meta: { t: 'herdr', workspaces: [{ agents: [{ pane_id: 'w1:p1', cwd: '/srv/running-first' }] }] },
    }
    assert.deepEqual(policy.computeHostDirs(sess, store), ['/srv/last-used', '/srv/running-first'])
    assert.equal(policy.computeHostDefaultDir(sess, store), '/srv/last-used')

    store.set(policy.LEGACY_RECENT_DIRS_KEY, JSON.stringify(['/srv/host-a-legacy']))
    const hostBSess = {
      id: 's8',
      host_id: 8,
      persistence: 'herdr',
      meta: { t: 'herdr', workspaces: [{ agents: [{ pane_id: 'w2:p1', cwd: '/srv/host-b-running' }] }] },
    }
    assert.equal(policy.computeHostDefaultDir(hostBSess, store), '/srv/host-b-running')
    assert.deepEqual(policy.computeHostDirs(hostBSess, store), ['/srv/host-b-running', '/srv/host-a-legacy'])
    const hostCEmpty = { id: 's9', host_id: 9, persistence: 'herdr', meta: { t: 'herdr', workspaces: [] } }
    assert.equal(policy.computeHostDefaultDir(hostCEmpty, store), '~/')
    assert.deepEqual(policy.computeHostDirs(hostCEmpty, store), ['/srv/host-a-legacy'])
  }
  // Item 6 & Round 3 Item 1: buildTerminalNewAgentAsk always preserves terminalSessionId
  // even when session metadata has not loaded yet.
  assert.deepEqual(
    policy.buildTerminalNewAgentAsk({ id: 'sess-b', host_id: 2, host_name: 'beta', persistence: 'herdr' }, 'sess-b'),
    { hostId: 2, hostName: 'beta', sessionId: 'sess-b', terminalSessionId: 'sess-b', lockHost: false, skipCurrentDir: true },
  )
  assert.deepEqual(
    policy.buildTerminalNewAgentAsk({ id: 'plain-b', host_id: 2, host_name: 'beta', persistence: 'none' }, 'plain-b'),
    { hostId: 2, hostName: 'beta', sessionId: undefined, terminalSessionId: 'plain-b', lockHost: false, skipCurrentDir: true },
  )
  assert.deepEqual(
    policy.buildTerminalNewAgentAsk(undefined, 'sess-pending'),
    { terminalSessionId: 'sess-pending', lockHost: false, skipCurrentDir: true },
  )
  // Item 12: dead symbols removed
  assert.equal('NEW_AGENT_ARIA_KEY' in policy, false, 'unused NEW_AGENT_ARIA_KEY must be removed')
}

// 3. Canonical agent order & preflight agent merge
{
  assert.deepEqual([...policy.STARTABLE_AGENT_KINDS], ['claude', 'codex', 'devin', 'opencode', 'agy'])
  const nowSec = Math.floor(Date.now() / 1000)
  assert.deepEqual(
    policy.mergePreflightAgents(
      { claude: 'installed', codex: 'installed' },
      { dir_ok: true, backend_ok: true, agents: { claude: 'installed', codex: 'missing' }, checked_at: nowSec },
      nowSec - 60,
      nowSec,
    ),
    { claude: 'installed', codex: 'missing' },
  )
  // Stale (>5m) missing host caps cleared when preflight failed
  const stale = policy.mergePreflightAgents(
    { claude: 'installed', codex: 'missing' },
    { dir_ok: true, backend_ok: true, preflight_failed: true },
    nowSec - 600,
    nowSec,
  )
  assert.equal(stale.codex, 'unknown')
}

// 4. Contract checks across wired source files (Quick-New overlay fully removed, legacy cleanup key kept)
{
  assert.equal(existsSync(fileURLToPath(new URL('../src/terminal/QuickNewOverlay.tsx', import.meta.url))), false)
  assert.equal(existsSync(fileURLToPath(new URL('../src/terminal/quickNewPolicy.ts', import.meta.url))), false)

  const storageSrc = readFileSync(fileURLToPath(new URL('../src/storage.ts', import.meta.url)), 'utf8')
  assert.match(storageSrc, /'corral\.quickNewTargets\.v1'/, 'legacy quickNewTargets key must remain in logout cleanup list')
  assert.match(storageSrc, /'corral\.newAgentDirsByHost'/)

  const paletteSrc = readFileSync(fileURLToPath(new URL('../src/palette.tsx', import.meta.url)), 'utf8')
  assert.match(paletteSrc, /key:\s*'c new'[\s\S]*?shortcut:\s*NEW_AGENT_KEY/)

  const settingsSrc = readFileSync(fileURLToPath(new URL('../src/pages/Settings.tsx', import.meta.url)), 'utf8')
  assert.match(settingsSrc, /settings\.general\.scNewAgent/)

  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  assert.match(convoSrc, /pageKeys\.newAgent/)

  const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
  assert.match(newAgentSrc, /agent-launch-info/)
  assert.match(newAgentSrc, /currentDir/)
  assert.match(newAgentSrc, /initialFocus='\.new-agent-kinds \[role="radio"\]\[aria-checked="true"\]'/)
  assert.doesNotMatch(newAgentSrc, /<datalist\b/)
  assert.doesNotMatch(newAgentSrc, /\bdirInputRef\b/)

  const appCss = readFileSync(fileURLToPath(new URL('../src/styles/app.css', import.meta.url)), 'utf8')
  assert.doesNotMatch(appCss, /\.quick-new\b/)
}

console.log('alma3 new-agent policy & shortcut unit tests: ok')
