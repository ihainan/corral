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
  reconcileUncertainNewAgent,
} = await import(`data:text/javascript;base64,${Buffer.from(policyJs).toString('base64')}`)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const dialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const storageSrc = readFileSync(fileURLToPath(new URL('../src/storage.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

// 1. Error classification: uncertain vs definite (including server-side recent_uncertain)
for (const code of ['network', 'aborted', 'unknown', 'in_progress', 'server', 'bad_gateway', 'gateway_timeout', 'timeout', 'herdr_unavailable', undefined]) {
  assert.equal(isUncertainNewAgentError(code), true, `code ${String(code)} must be treated as uncertain`)
}
for (const code of ['bad_folder', 'sftp_unavailable', 'invalid_model', 'read_only_agent', 'no_session', 'ssh_channels_busy', 'herdr_busy', 'start_failed', 'busy', 'recent_uncertain', 'bad_request']) {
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

// 3. Reconciliation: closed pane (gone) stops immediately and returns gone
{
  let calls = 0
  const outcome = await reconcileUncertainNewAgent({
    maxAttempts: 4,
    delayMs: 0,
    sleep: async () => {},
    check: async () => {
      calls++
      return { status: 'gone', workspace: 'w9', pane: 'w9:p1' }
    },
  })
  assert.equal(calls, 1, 'gone must stop immediately without retrying')
  assert.equal(outcome.outcome, 'gone')
}

// 4. Reconciliation: transient network error on first check, then found on retry (preserving prompt_sent=false)
{
  let calls = 0
  const outcome = await reconcileUncertainNewAgent({
    maxAttempts: 4,
    delayMs: 0,
    sleep: async () => {},
    check: async () => {
      calls++
      if (calls === 1) throw new Error('network timeout')
      return { status: 'found', workspace: 'w9', pane: 'w9:p1', prompt_sent: false }
    },
  })
  assert.equal(calls, 2)
  assert.equal(outcome.outcome, 'found')
  assert.equal(outcome.result.pane, 'w9:p1')
  assert.equal(outcome.result.prompt_sent, false)
}

// 5. Reconciliation: definite failure surfaced cleanly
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

// 6. Reconciliation: persistent not_found stops quickly and reports unknown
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

// 7. Server-side duplicate guard & key-only /agents/check contract (no sessionStorage store)
assert.doesNotMatch(dialogSrc, /UncertainLaunchStore|uncertainLaunchStore/, 'frontend must not use sessionStorage UncertainLaunchStore')
assert.doesNotMatch(storageSrc, /corral\.newAgentUncertain/, 'storage.ts must not keep legacy corral.newAgentUncertain key')
assert.doesNotMatch(dialogSrc, /known_panes/, 'frontend must not send known_panes to /agents/check')
assert.match(dialogSrc, /err\.code === 'recent_uncertain'/, 'NewAgentDialog must handle server 409 recent_uncertain')
assert.match(dialogSrc, /confirm_duplicate:\s*true/, 'NewAgentDialog must send confirm_duplicate: true when user confirms')
assert.match(dialogSrc, /reconciled\.outcome === 'gone'/, 'NewAgentDialog must handle gone status from /agents/check')
assert.match(dialogSrc, /newAgent\.paneGone/, 'NewAgentDialog must display newAgent.paneGone when pane closed')
assert.match(dialogSrc, /newAgent\.devinPromptDraft/, 'NewAgentDialog must notify user when Devin initial prompt stays in draft')

// 8. Bilingual i18n keys, list action, duplicate warning, and narrow-screen wrap CSS
for (const key of [
  'newAgent.checking',
  'newAgent.viewList',
  'newAgent.checkAgain',
  'newAgent.dupWarn',
  'newAgent.startAnyway',
  'newAgent.paneGone',
  'newAgent.devinPromptDraft',
  'newAgent.devinPromptManual',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(matches?.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
}
assert.match(dialogSrc, /\/api\/sessions\/\$\{.*\}\/agents\/check/, 'NewAgentDialog must reconcile via /agents/check')
assert.match(dialogSrc, /newAgent\.viewList/, 'NewAgentDialog must provide an entry to view the agent list')
assert.match(dialogSrc, /newAgent\.dupWarn/, 'NewAgentDialog must warn before duplicate start')
assert.match(termCss, /\.new-agent-uncertain-acts\s*\{[^}]*flex-wrap:\s*wrap;/, 'uncertain action buttons must wrap cleanly on narrow screens')

console.log('newAgent reconciliation & anti-duplicate: all tests passed')
