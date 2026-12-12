import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const policyPath = fileURLToPath(new URL('../src/terminal/newAgentPolicy.ts', import.meta.url))
const policySrc = readFileSync(policyPath, 'utf8')
const { outputText: policyJs } = ts.transpileModule(policySrc, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const {
  isUncertainNewAgentError,
  UncertainLaunchStore,
  reconcileUncertainNewAgent,
  collectSessionPaneIds,
  UNCERTAIN_LAUNCH_TTL_MS,
} = await import(`data:text/javascript;base64,${Buffer.from(policyJs).toString('base64')}`)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const dialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

// 1. Error classification: uncertain vs definite
for (const code of ['network', 'aborted', 'unknown', 'in_progress', 'server', 'bad_gateway', 'gateway_timeout', 'timeout', 'herdr_unavailable', undefined]) {
  assert.equal(isUncertainNewAgentError(code), true, `code ${String(code)} must be treated as uncertain`)
}
for (const code of ['bad_folder', 'sftp_unavailable', 'invalid_model', 'read_only_agent', 'no_session', 'ssh_channels_busy', 'herdr_busy', 'start_failed', 'busy', 'bad_request']) {
  assert.equal(isUncertainNewAgentError(code), false, `code ${code} must be treated as definite failure`)
}

// 2. Reconciliation: slow response (in_progress -> found) jumps straight to new pane
{
  let calls = 0
  const outcome = await reconcileUncertainNewAgent({
    maxAttempts: 4,
    delayMs: 0,
    sleep: async () => {},
    check: async () => {
      calls++
      if (calls < 3) return { status: 'in_progress' }
      return { status: 'found', workspace: 'w8', pane: 'w8:p1' }
    },
  })
  assert.equal(calls, 3)
  assert.equal(outcome.outcome, 'found')
  assert.equal(outcome.result.pane, 'w8:p1')
}

// 3. Reconciliation: transient network error on first check, then found on retry
{
  let calls = 0
  const outcome = await reconcileUncertainNewAgent({
    maxAttempts: 4,
    delayMs: 0,
    sleep: async () => {},
    check: async () => {
      calls++
      if (calls === 1) throw new Error('network timeout')
      return { status: 'found', workspace: 'w9', pane: 'w9:p1' }
    },
  })
  assert.equal(calls, 2)
  assert.equal(outcome.outcome, 'found')
  assert.equal(outcome.result.pane, 'w9:p1')
}

// 4. Reconciliation: definite failure surfaced cleanly
{
  const outcome = await reconcileUncertainNewAgent({
    maxAttempts: 3,
    delayMs: 0,
    sleep: async () => {},
    check: async () => ({ status: 'failed', error: 'start_failed', message: 'codex exited', extra: { closed: true } }),
  })
  assert.equal(outcome.outcome, 'failed')
  assert.equal(outcome.error, 'start_failed')
}

// 5. Reconciliation: persistent not_found stops quickly and reports unknown
{
  let calls = 0
  const outcome = await reconcileUncertainNewAgent({
    maxAttempts: 4,
    delayMs: 0,
    sleep: async () => {},
    check: async () => {
      calls++
      return { status: 'not_found' }
    },
  })
  assert.equal(calls, 2, 'not_found retries once for detection lag then stops')
  assert.equal(outcome.outcome, 'unknown')
}

// 6. Anti-duplicate store: blocks repeat start for same (session, dir, kind) even across dialog reopen & trailing slash
{
  const backing = new Map()
  const storage = {
    get: (k) => backing.get(k) ?? null,
    set: (k, v) => backing.set(k, v),
    remove: (k) => backing.delete(k),
  }
  const t0 = Date.now()
  const store1 = new UncertainLaunchStore(storage, t0)
  store1.record(
    {
      sessionId: 'sess-1',
      dir: '/home/alice/proj/',
      kind: 'codex',
      startedAt: t0,
      key: 'key-12345678',
      knownPanes: ['w1:p1', 'w2:p1'],
    },
    t0,
  )

  // Reopen dialog (new store instance backed by same sessionStorage)
  const store2 = new UncertainLaunchStore(storage, t0 + 5000)
  const hit = store2.find('sess-1', '/home/alice/proj', 'codex', t0 + 5000)
  assert.ok(hit, 'same session + dir + kind hits duplicate guard')
  assert.equal(hit.key, 'key-12345678')

  // Different agent kind or different dir does not block
  assert.equal(store2.find('sess-1', '/home/alice/proj', 'claude', t0 + 5000), undefined)
  assert.equal(store2.find('sess-1', '/home/alice/other', 'codex', t0 + 5000), undefined)

  // Expired record clears automatically
  assert.equal(store2.find('sess-1', '/home/alice/proj', 'codex', t0 + UNCERTAIN_LAUNCH_TTL_MS + 1), undefined)
}

// 7. collectSessionPaneIds extracts all existing panes for exclusion
{
  const ids = collectSessionPaneIds({
    meta: {
      t: 'herdr',
      workspaces: [
        { agents: [{ pane_id: 'w1:p1' }, { pane_id: 'w1:p2' }] },
        { agents: [{ pane_id: 'w2:p1' }] },
      ],
    },
  })
  assert.deepEqual(ids, ['w1:p1', 'w1:p2', 'w2:p1'])
}

// 8. Bilingual i18n keys, list action, duplicate warning, and narrow-screen wrap CSS
for (const key of ['newAgent.checking', 'newAgent.viewList', 'newAgent.checkAgain', 'newAgent.dupWarn', 'newAgent.startAnyway']) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(matches?.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
}
assert.match(dialogSrc, /\/api\/sessions\/\$\{.*\}\/agents\/check/, 'NewAgentDialog must reconcile via /agents/check')
assert.match(dialogSrc, /newAgent\.viewList/, 'NewAgentDialog must provide an entry to view the agent list')
assert.match(dialogSrc, /newAgent\.dupWarn/, 'NewAgentDialog must warn before duplicate start')
assert.match(termCss, /\.new-agent-uncertain-acts\s*\{[^}]*flex-wrap:\s*wrap;/, 'uncertain action buttons must wrap cleanly on narrow screens')

console.log('newAgent reconciliation & anti-duplicate: all tests passed')
