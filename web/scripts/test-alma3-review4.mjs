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

const qPolicy = await loadTS('../src/terminal/quickNewPolicy.ts')
const naPolicy = await loadTS('../src/terminal/newAgentPolicy.ts')
const quickNewSrc = readFileSync(fileURLToPath(new URL('../src/terminal/QuickNewOverlay.tsx', import.meta.url)), 'utf8')
const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const uiSrc = readFileSync(fileURLToPath(new URL('../src/components/ui.tsx', import.meta.url)), 'utf8')

const failures = []
function check(name, fn) {
  try {
    fn()
    console.log(`PASS: ${name}`)
  } catch (err) {
    failures.push(`${name}: ${err?.message || err}`)
    console.log(`FAIL: ${name}: ${err?.message || err}`)
  }
}

// Finding #1: tmux /agents succeeds, then /api/sessions attach fails (e.g. 429 busy) ->
// must NOT clear idempotency key or issue a duplicate /agents call on retry.
check('Finding #1: tmux attach failure preserves created session / idempotency key', () => {
  assert.match(
    quickNewSrc,
    /pendingTmuxAttachRef/,
    'must preserve already-created tmux attach across /api/sessions 429 retry without re-calling /agents',
  )
})

// Finding #2 (FE): stale host caps marking codex missing + preflightFailed=true must NOT block launch
check('Finding #2 (FE): stale host missing + preflightFailed does not block launch', () => {
  const staleAt = Math.floor(Date.now() / 1000) - 600 // 10 minutes ago (>5m TTL)
  const items = qPolicy.buildQuickNewItems({
    hostAgents: { claude: 'installed', codex: 'missing' },
    hostCapsCheckedAt: staleAt,
    preflightFailed: true,
  })
  const codex = items.find((x) => x.id === 'codex')
  assert.equal(codex.installed, true, 'stale host caps must not block codex when preflight failed')
})

// Finding #4 (FE): plain shell session (persistence: "none") must NOT be selected as agent-capable target session
check('Finding #4 (FE): buildQuickNewTargets skips plain shell session when tmux exists', () => {
  const mem = new Map()
  const store = { get: (k) => mem.get(k) ?? null, set: (k, v) => mem.set(k, v) }
  const targets = qPolicy.buildQuickNewTargets({
    current: { hostId: 1, hostName: 'box', dir: '/work', sessionId: 's-plain' },
    hosts: [{ id: 1, name: 'box' }],
    sessions: [
      { id: 's-plain', host_id: 1, host_name: 'box', persistence: 'none' },
      { id: 's-tmux', host_id: 1, host_name: 'box', persistence: 'tmux' },
    ],
    store,
  })
  assert.equal(targets[0].sessionId, 's-tmux', 'must pick tmux session instead of plain shell session')
})

// Finding #5: no running mux session + Terminal launch with non-home dir must create mux session when available,
// and on plain-shell-only hosts must not falsely record the ignored non-home dir.
check('Finding #5: Terminal without running mux uses mux for dir or records ~/ for plain shell', () => {
  assert.equal(typeof qPolicy.resolveTerminalNoMuxPlan, 'function', 'resolveTerminalNoMuxPlan helper must exist')
  const withMux = qPolicy.resolveTerminalNoMuxPlan({
    dir: '/work/project',
    hasMuxOption: true,
  })
  assert.equal(withMux.mode, 'create_mux', 'host with herdr/tmux should create mux session so /work/project is respected')
  const plainOnly = qPolicy.resolveTerminalNoMuxPlan({
    dir: '/work/project',
    hasMuxOption: false,
  })
  assert.equal(plainOnly.mode, 'plain_shell')
  assert.equal(plainOnly.recordDir, '~/', 'plain shell ignores /work/project so MRU must record ~/ instead')
})

// Finding #6: full NewAgentDialog must honor confirmed preflight failures (missing agent, missing dir, unavailable backend)
check('Finding #6: NewAgentDialog honors live preflight failures and blocks submit', () => {
  assert.equal(typeof qPolicy.mergePreflightAgents, 'function', 'mergePreflightAgents helper must exist')
  const merged = qPolicy.mergePreflightAgents(
    { claude: 'installed', codex: 'installed' },
    { dir_ok: true, backend_ok: true, agents: { claude: 'installed', codex: 'missing' } },
  )
  assert.equal(merged.codex, 'missing', 'live preflight missing must override stale host installed')
  const degraded = qPolicy.mergePreflightAgents(
    { claude: 'installed', codex: 'missing' },
    { dir_ok: true, backend_ok: true, preflight_failed: true },
    Math.floor(Date.now() / 1000) - 600,
  )
  assert.notEqual(degraded.codex, 'missing', 'failed preflight must not keep stale missing')
  assert.match(newAgentSrc, /mergePreflightAgents/, 'newAgent.tsx must merge live preflight agents')
  assert.match(newAgentSrc, /preflightBlocksSubmit/, 'newAgent.tsx must block submit on confirmed preflight failure')
})

// Finding #8: Quick-New launch from /agents must capture pre-launch focus snapshot so started() auto-focuses the new agent
check('Finding #8: Quick-New captures pre-launch focus snapshot in AgentsChat', () => {
  assert.match(agentsChatSrc, /QUICK_NEW_OPENED|OPEN_QUICK_NEW/, 'AgentsChat must snapshot newAgentOriginRef when Quick-New opens')
  assert.match(quickNewSrc, /QUICK_NEW_OPENED/, 'QuickNewOverlay must notify AgentsChat when mounted')
})

// Finding #9: auto-created tmux with in_session: true returning non-empty pane must reconcile with listAgents entry
check('Finding #9: findArrivingEntry matches auto-created tmux in_session pane', () => {
  const sess = { id: 's-new-tmux', host_id: 2, persistence: 'tmux', mux_session: 'corral-1', tmux_session_id: '$1', tmux_socket: '' }
  // Entry produced by listAgents() once the agent is detected in pane %2
  const realEntry = {
    s: sess,
    pane: '%2',
    key: 's-new-tmux\0%2',
  }
  // Arriving state when started() used tmuxKey(s) while carrying pane: '%2'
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

// Finding #10: logout must clear module-level currentQuickNewCtx in QuickNewOverlay
check('Finding #10: logout clears module-level quick-new context', () => {
  assert.match(quickNewSrc, /onAuthChange\(\(\) => \{[\s\S]*?currentQuickNewCtx = null/, 'onAuthChange must clear currentQuickNewCtx')
})

// Finding #11: Tab / Shift+Tab must reach More options and Copy buttons (use initialFocus, not pinFocus)
check('Finding #11: Dialog supports initialFocus without pinning Tab and QuickNewOverlay uses it', () => {
  assert.match(uiSrc, /initialFocus\?:\s*string/, 'Dialog / useFocusTrap must support initialFocus prop without trapping Tab')
  assert.match(quickNewSrc, /initialFocus='\[role="listbox"\]'/, 'QuickNewOverlay must use initialFocus instead of pinFocus')
  assert.doesNotMatch(quickNewSrc, /pinFocus='\[role="listbox"\]'/, 'QuickNewOverlay must not pin Tab forever on listbox')
})

// Finding #12: switching dir in NewAgentDialog clears old launchInfo immediately before fetch
check('Finding #12: NewAgentDialog clears launchInfo immediately on dir/session change', () => {
  assert.match(
    newAgentSrc,
    /useEffect\(\(\) => \{\s*const seq = \+\+launchInfoSeq\.current[\s\S]{0,300}setLaunchInfo\(null\)/,
    'must clear stale launchInfo at the start of the effect before debounce/fetch on dir/session change',
  )
})

if (failures.length > 0) {
  console.error(`\n${failures.length} review4 checks failed`)
  process.exit(1)
}
console.log('\nall 10 review4 frontend checks passed')
