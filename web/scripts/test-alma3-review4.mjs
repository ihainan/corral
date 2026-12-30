import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTS(relPath, transforms = []) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  let src = readFileSync(full, 'utf8')
  for (const [from, to] of transforms) src = src.replace(from, to)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const naPolicy = await loadTS('../src/terminal/newAgentPolicy.ts')
const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const appSrc = readFileSync(fileURLToPath(new URL('../src/app.tsx', import.meta.url)), 'utf8')
const uiSrc = readFileSync(fileURLToPath(new URL('../src/components/ui.tsx', import.meta.url)), 'utf8')

const failures = []
async function check(name, fn) {
  try {
    await fn()
    console.log(`PASS: ${name}`)
  } catch (err) {
    failures.push(`${name}: ${err?.message || err}`)
    console.log(`FAIL: ${name}: ${err?.message || err}`)
  }
}

// Finding #2 (FE): stale host caps marking codex missing + preflightFailed=true must NOT block launch
await check('Finding #2 (FE): stale host missing + preflightFailed does not block launch', () => {
  const staleAt = Math.floor(Date.now() / 1000) - 600 // 10 minutes ago (>5m TTL)
  const merged = naPolicy.mergePreflightAgents(
    { claude: 'installed', codex: 'missing' },
    { dir_ok: true, backend_ok: true, preflight_failed: true },
    staleAt,
  )
  assert.notEqual(merged.codex, 'missing', 'stale host caps must not block codex when preflight failed')
  const resolved = naPolicy.resolveHostAgentKinds(merged)
  assert.ok(resolved.kinds.includes('codex'), 'codex must remain selectable when host caps are stale and preflight failed')
})

// Finding #6: NewAgentDialog must honor confirmed preflight failures (missing agent, missing dir, unavailable backend)
await check('Finding #6: NewAgentDialog honors live preflight failures and blocks submit', () => {
  assert.equal(typeof naPolicy.mergePreflightAgents, 'function', 'mergePreflightAgents helper must exist')
  const merged = naPolicy.mergePreflightAgents(
    { claude: 'installed', codex: 'installed' },
    { dir_ok: true, backend_ok: true, agents: { claude: 'installed', codex: 'missing' } },
  )
  assert.equal(merged.codex, 'missing', 'live preflight missing must override stale host installed')
  const degraded = naPolicy.mergePreflightAgents(
    { claude: 'installed', codex: 'missing' },
    { dir_ok: true, backend_ok: true, preflight_failed: true },
    Math.floor(Date.now() / 1000) - 600,
  )
  assert.notEqual(degraded.codex, 'missing', 'failed preflight must not keep stale missing')
  assert.match(newAgentSrc, /mergePreflightAgents/, 'newAgent.tsx must merge live preflight agents')
  assert.match(newAgentSrc, /preflightBlocksSubmit/, 'newAgent.tsx must block submit on confirmed preflight failure')
})

// Finding #9: auto-created tmux with in_session: true returning non-empty pane must reconcile with listAgents entry
await check('Finding #9: findArrivingEntry matches auto-created tmux in_session pane', () => {
  const sess = { id: 's-new-tmux', host_id: 2, persistence: 'tmux', mux_session: 'corral-1', tmux_session_id: '$1', tmux_socket: '' }
  const realEntry = {
    s: sess,
    pane: '%2',
    key: 's-new-tmux\0%2',
  }
  const arriving = {
    reqId: 'req-1',
    s: sess,
    pane: '%2',
    key: 'tmux:s-new-tmux',
    until: Date.now() + 30000,
    openInSplit: false,
    notified: false,
  }
  const hit = naPolicy.findArrivingEntry([realEntry], arriving)
  assert.equal(hit, realEntry, 'findArrivingEntry must match real tmux pane row even when pane is non-empty')
  assert.match(
    agentsChatSrc,
    /s\.persistence === 'tmux' && !pane \? tmuxKey\(s\) : agentKey\(s, pane\)/,
    'AgentsChat started() should key tmux in_session launches with pane using agentKey(s, pane)',
  )
})

// Finding #10: behavioral check — an ask queued before sign-out is cleared by real signOut()
await check('Finding #10: sign-out clears pending new-agent ask so dialog does not open afterwards', async () => {
  // Compile askNewAgent / takeNewAgentAsk / clearNewAgentAsk from real newAgentIntent.ts (module-level handoff block)
  const intentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgentIntent.ts', import.meta.url)), 'utf8')
  const handoffStart = intentSrc.indexOf("export const NEW_AGENT = 'corral:new-agent'")
  assert.ok(handoffStart >= 0, 'expected newAgentIntent handoff block')
  const handoffOut = ts.transpileModule(
    'type StartableAgentKind = string\n' + intentSrc.slice(handoffStart),
    { compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 } },
  ).outputText
  const origWindow = globalThis.window
  const dispatched = []
  globalThis.window = { dispatchEvent: (ev) => dispatched.push(ev.type) }
  const handoff = await import(`data:text/javascript;base64,${Buffer.from(handoffOut).toString('base64')}`)

  // Compile real signOut + signOutOnce from app.tsx with stubbed collaborators
  const signOutStart = appSrc.indexOf('let signingOut:')
  const signOutEnd = appSrc.indexOf('// A user may be looking at a host', signOutStart)
  const fallbackEnd = signOutEnd > signOutStart ? signOutEnd : appSrc.indexOf('\nfunction ', signOutStart)
  assert.ok(signOutStart > 0 && fallbackEnd > signOutStart, 'expected signOut block in app.tsx')
  const signOutCode =
    `const { api, ApiError, allowLeave, clearAllToasts, clearNewAgentAsk, clearPlainHintMemory, clearUserStorage, disablePush, forgetColours, forgetConversations, forgetCorraldCache, forgetSessions, freezePrefs, navigate, readLastStoredUserId, resetPrefsSession, sendPendingPrefs, setStorageUser, storageUser, t } = globalThis.__r4SignOut;\n` +
    appSrc.slice(signOutStart, fallbackEnd)
  const signOutOut = ts.transpileModule(signOutCode, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  let meVal = { id: 1, username: 'alice' }
  let navigatedTo = ''
  globalThis.__r4SignOut = {
    api: async () => ({}),
    ApiError: class extends Error {},
    allowLeave: () => {},
    clearAllToasts: () => {},
    clearNewAgentAsk: handoff.clearNewAgentAsk,
    clearPlainHintMemory: () => {},
    clearUserStorage: () => true,
    disablePush: async () => {},
    forgetColours: () => {},
    forgetConversations: () => {},
    forgetCorraldCache: () => {},
    forgetSessions: () => {},
    freezePrefs: () => {},
    navigate: (to) => { navigatedTo = to },
    readLastStoredUserId: () => 1,
    resetPrefsSession: () => {},
    sendPendingPrefs: async () => {},
    setStorageUser: () => {},
    storageUser: () => 1,
    t: (k) => k,
  }
  const { signOut } = await import(`data:text/javascript;base64,${Buffer.from(signOutOut).toString('base64')}`)

  try {
    // Queue a pending ask before signing out.
    handoff.askNewAgent({ hostId: 1, hostName: 'host-a', dir: '/srv/app' })
    // Sign out via real app.tsx signOut().
    await signOut((m) => { meVal = m }, () => {})
    assert.equal(meVal, null, 'signOut must clear signed-in user')
    assert.equal(navigatedTo, '/login', 'signOut must navigate to /login')
    // After sign-out, AgentsChat mounting must NOT see the stale ask.
    assert.equal(
      handoff.takeNewAgentAsk(),
      null,
      'pending new-agent ask made before sign-out must be cleared and never open dialog afterwards',
    )
  } finally {
    globalThis.window = origWindow
    delete globalThis.__r4SignOut
  }
})

// Finding #11: Tab / Shift+Tab must not be trapped (use initialFocus, not pinFocus)
await check('Finding #11: Dialog supports initialFocus without pinning Tab and NewAgentDialog uses it', () => {
  assert.match(uiSrc, /initialFocus\?:\s*string/, 'Dialog / useFocusTrap must support initialFocus prop without trapping Tab')
  assert.match(newAgentSrc, /initialFocus='\.new-agent-kinds \[role="radio"\]\[aria-checked="true"\]'/, 'NewAgentDialog must use initialFocus on checked agent card')
  assert.doesNotMatch(newAgentSrc, /pinFocus=/, 'NewAgentDialog must not pin Tab forever')
})

// Finding #12: switching dir in NewAgentDialog clears old launchInfo immediately before fetch
await check('Finding #12: NewAgentDialog clears launchInfo immediately on dir/session change', () => {
  assert.match(
    newAgentSrc,
    /useEffect\(\(\) => \{\s*const seq = \+\+launchInfoSeq\.current[\s\S]{0,160}setLaunchInfoRec\(null\)/,
    'must clear stale launchInfo at the start of the effect before debounce/fetch on dir/session change',
  )
})

if (failures.length > 0) {
  console.error(`\n${failures.length} review4 checks failed`)
  process.exit(1)
}
console.log('\nall review4 frontend checks passed')
