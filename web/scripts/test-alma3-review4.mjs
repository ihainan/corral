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
function check(name, fn) {
  try {
    fn()
    console.log(`PASS: ${name}`)
  } catch (err) {
    failures.push(`${name}: ${err?.message || err}`)
    console.log(`FAIL: ${name}: ${err?.message || err}`)
  }
}

// Finding #2 (FE): stale host caps marking codex missing + preflightFailed=true must NOT block launch
check('Finding #2 (FE): stale host missing + preflightFailed does not block launch', () => {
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
check('Finding #6: NewAgentDialog honors live preflight failures and blocks submit', () => {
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
check('Finding #9: findArrivingEntry matches auto-created tmux in_session pane', () => {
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

// Finding #10: logout / auth change clears pending new-agent request
check('Finding #10: logout clears pending new-agent ask', () => {
  assert.match(appSrc, /clearNewAgentAsk\(\)/, 'app.tsx must clear pending new-agent ask on logout / auth change')
})

// Finding #11: Tab / Shift+Tab must not be trapped (use initialFocus, not pinFocus)
check('Finding #11: Dialog supports initialFocus without pinning Tab and NewAgentDialog uses it', () => {
  assert.match(uiSrc, /initialFocus\?:\s*string/, 'Dialog / useFocusTrap must support initialFocus prop without trapping Tab')
  assert.match(newAgentSrc, /initialFocus='\.new-agent-kinds \[role="radio"\]\[aria-checked="true"\]'/, 'NewAgentDialog must use initialFocus on checked agent card')
  assert.doesNotMatch(newAgentSrc, /pinFocus=/, 'NewAgentDialog must not pin Tab forever')
})

// Finding #12: switching dir in NewAgentDialog clears old launchInfo immediately before fetch
check('Finding #12: NewAgentDialog clears launchInfo immediately on dir/session change', () => {
  assert.match(
    newAgentSrc,
    /useEffect\(\(\) => \{\s*const seq = \+\+launchInfoSeq\.current[\s\S]{0,160}setLaunchInfo\(null\)/,
    'must clear stale launchInfo at the start of the effect before debounce/fetch on dir/session change',
  )
})

if (failures.length > 0) {
  console.error(`\n${failures.length} review4 checks failed`)
  process.exit(1)
}
console.log('\nall review4 frontend checks passed')
