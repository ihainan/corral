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
  buildForkTmuxOpen,
  isPrePaneCreateStage,
  isPrePaneUnknownNewAgentError,
  isUncertainNewAgentError,
  newAgentRequestSig,
  reconcileUncertainNewAgent,
  resolveCodexForkToasts,
  resolveNewAgentDraft,
  shouldPreserveNewAgentKey,
} = await import(`data:text/javascript;base64,${Buffer.from(policyJs).toString('base64')}`)

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const dialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
const agentOpsSrc = readFileSync(fileURLToPath(new URL('../src/terminal/agentOps.tsx', import.meta.url)), 'utf8')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const storageSrc = readFileSync(fileURLToPath(new URL('../src/storage.ts', import.meta.url)), 'utf8')
const termCss = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

// 1. Error classification: uncertain vs definite (including pre-pane 5xx, gone, recent_uncertain)
for (const code of ['network', 'aborted', 'unknown', 'uncertain', 'in_progress', 'internal', 'server', 'bad_gateway', 'gateway_timeout', 'timeout', undefined]) {
  assert.equal(isUncertainNewAgentError(code), true, `code ${String(code)} must be treated as uncertain`)
}
for (const code of [
  'bad_folder',
  'not_a_folder',
  'file_not_found',
  'permission_denied',
  'sftp_unavailable',
  'sftp_timeout',
  'sftp_failed',
  'herdr_unavailable',
  'invalid_model',
  'read_only_agent',
  'no_session',
  'bad_message',
  'ssh_channels_busy',
  'herdr_busy',
  'start_failed',
  'busy',
  'recent_uncertain',
  'gone',
  'bad_request',
]) {
  assert.equal(isUncertainNewAgentError(code), false, `code ${code} must be treated as definite failure`)
}

// 1b. Idempotency key preservation: only uncertain outcomes keep the key; definite failures discard it
assert.equal(shouldPreserveNewAgentKey({ code: 'unknown' }), true, 'unknown keeps key')
assert.equal(shouldPreserveNewAgentKey({ code: 'uncertain' }), true, 'uncertain keeps key')
assert.equal(shouldPreserveNewAgentKey({ code: 'network' }), true, 'network keeps key')
assert.equal(shouldPreserveNewAgentKey({ code: 'internal' }), true, 'proxy 5xx keeps key')
assert.equal(shouldPreserveNewAgentKey({ code: 'in_progress' }), true, 'in_progress keeps key')
assert.equal(shouldPreserveNewAgentKey(undefined), true, 'undefined error keeps key')
assert.equal(shouldPreserveNewAgentKey({ code: 'start_failed', extra: {} }), true, 'tmux start_failed without closed bool keeps key')
assert.equal(shouldPreserveNewAgentKey({ code: 'herdr_unavailable' }), false, 'pre-pane 502 herdr_unavailable discards key')
assert.equal(shouldPreserveNewAgentKey({ code: 'sftp_timeout' }), false, 'pre-pane 504 sftp_timeout discards key')
assert.equal(shouldPreserveNewAgentKey({ code: 'sftp_failed' }), false, 'pre-pane 502 sftp_failed discards key')
assert.equal(shouldPreserveNewAgentKey({ code: 'gone' }), false, '410 gone discards key')
assert.equal(shouldPreserveNewAgentKey({ code: 'start_failed', extra: { closed: true } }), false, 'start_failed closed=true discards key')
assert.equal(shouldPreserveNewAgentKey({ code: 'start_failed', extra: { closed: false } }), false, 'start_failed closed=false (confirmed not running) discards key')
assert.equal(shouldPreserveNewAgentKey({ code: 'bad_folder' }), false, 'bad_folder discards key')

// 1b-2. Pre-pane unknown errors (pane == "" from create_workspace / split_pane / create_worktree)
//       are non-reconcilable and must discard the dead idempotency key, whereas start_agent
//       with a known pane ID preserves the key and Check again flow.
assert.equal(isPrePaneCreateStage('create_workspace'), true)
assert.equal(isPrePaneCreateStage('split_pane'), true)
assert.equal(isPrePaneCreateStage('create_worktree'), true)
assert.equal(isPrePaneCreateStage('start_agent'), false)
assert.equal(isPrePaneCreateStage(undefined), false)

assert.equal(
  isPrePaneUnknownNewAgentError({ code: 'unknown', extra: { workspace: '', pane: '', stage: 'create_workspace' } }),
  true,
  'create_workspace 502 with empty pane is non-reconcilable',
)
assert.equal(
  isPrePaneUnknownNewAgentError({ code: 'unknown', extra: { workspace: '', pane: '', stage: 'split_pane' } }),
  true,
  'split_pane 502 with empty pane is non-reconcilable',
)
assert.equal(
  isPrePaneUnknownNewAgentError({ code: 'unknown', extra: { workspace: '', pane: '', stage: 'create_worktree' } }),
  true,
  'create_worktree 502 with empty pane is non-reconcilable',
)
assert.equal(
  isPrePaneUnknownNewAgentError({ code: 'unknown', extra: { workspace: '' } }),
  true,
  'legacy server 502 unknown with workspace only and no pane is non-reconcilable',
)
assert.equal(
  isPrePaneUnknownNewAgentError({ code: 'unknown', extra: { workspace: 'w9', pane: 'w9:p1', stage: 'start_agent' } }),
  false,
  'start_agent 502 with known pane remains reconcilable',
)
assert.equal(
  isPrePaneUnknownNewAgentError({ code: 'unknown' }),
  false,
  'bare unknown without extra stays reconcilable',
)
assert.equal(
  shouldPreserveNewAgentKey({ code: 'unknown', extra: { workspace: '', pane: '', stage: 'create_workspace' } }),
  false,
  'pre-pane unknown must discard key so retry sends a fresh request',
)
assert.equal(
  shouldPreserveNewAgentKey({ code: 'unknown', extra: { workspace: 'w9', pane: 'w9:p1', stage: 'start_agent' } }),
  true,
  'post-pane unknown must preserve key for Check again reconciliation',
)

assert.match(
  dialogSrc,
  /const reqSig = newAgentRequestSig\(preBodySig, targetSigId\)\s*\n\s*const reqKey = keyOf\(reqSig\)/,
  'NewAgentDialog must compute idempotency signature via newAgentRequestSig (excluding confirm_duplicate)',
)
assert.match(
  agentOpsSrc,
  /const reqKey = keyOf\(newAgentRequestSig\(body\)\)/,
  'ForkDialog must compute idempotency signature via newAgentRequestSig (excluding confirm_duplicate)',
)

// 1b-3. Regression (P1-2): confirm_duplicate must be excluded from idempotency sig so that:
//       Attempt 1 pre-pane 502 [key A] -> Retry confirm_duplicate=true post-pane 502 [key B]
//       -> Check again [key B] -> normal Start / Fork without confirm_duplicate [STILL key B].
{
  const baseNewBody = { dir: '/home/dev/repo', kind: 'codex', label: 'demo', resume: '', fork: false, worktree: false }
  assert.equal(
    newAgentRequestSig({ ...baseNewBody, confirm_duplicate: true }, 'sess-1'),
    newAgentRequestSig(baseNewBody, 'sess-1'),
    'NewAgentDialog sig must ignore confirm_duplicate',
  )
  assert.notEqual(
    newAgentRequestSig({ ...baseNewBody, dir: '/home/dev/other' }, 'sess-1'),
    newAgentRequestSig(baseNewBody, 'sess-1'),
    'NewAgentDialog sig must still change when launch parameters change',
  )

  const baseForkBody = { dir: '/home/dev/repo', kind: 'codex', label: 'forked', resume: '11111111-2222-4333-8444-555555555555', fork: true, at: '' }
  assert.equal(
    newAgentRequestSig({ ...baseForkBody, confirm_duplicate: true }),
    newAgentRequestSig(baseForkBody),
    'ForkDialog sig must ignore confirm_duplicate',
  )

  for (const mode of ['newAgent', 'fork']) {
    let seq = 0
    const mintKey = () => `key-${++seq}`
    const keyFor = { sig: '', key: '' }
    const keyOf = (sig) => {
      if (keyFor.sig !== sig) {
        keyFor.sig = sig
        keyFor.key = mintKey()
      }
      return keyFor.key
    }
    let uncertainRec = null
    const baseBody = mode === 'newAgent' ? baseNewBody : baseForkBody
    const sessionPrefix = mode === 'newAgent' ? 'sess-1' : undefined

    const submitAttempt = async (opts, serverResponse) => {
      const confirmDuplicate = Boolean(opts?.confirmDuplicate || uncertainRec?.noPane)
      if (confirmDuplicate) {
        keyFor.sig = ''
      }
      uncertainRec = null
      const body = { ...baseBody, ...(confirmDuplicate ? { confirm_duplicate: true } : {}) }
      const reqKey = keyOf(newAgentRequestSig(body, sessionPrefix))
      const err = serverResponse
      if (!shouldPreserveNewAgentKey(err)) {
        keyFor.sig = ''
      }
      if (isPrePaneUnknownNewAgentError(err)) {
        uncertainRec = { key: reqKey, noPane: true }
        return { reqKey, confirmDuplicate, polled: false }
      }
      const checkedKeys = []
      const reconciled = await reconcileUncertainNewAgent({
        maxAttempts: 2,
        delayMs: 0,
        sleep: async () => {},
        check: async () => {
          checkedKeys.push(reqKey)
          return { status: 'uncertain' }
        },
      })
      assert.equal(reconciled.outcome, 'unknown')
      uncertainRec = { key: reqKey, pane: err.extra.pane, workspace: err.extra.workspace }
      return { reqKey, confirmDuplicate, polled: true, checkedKeys }
    }

    // Step 1: Attempt 1 fails pre-pane 502 -> key A minted and discarded.
    const step1 = await submitAttempt(undefined, { code: 'unknown', extra: { workspace: '', pane: '', stage: 'create_workspace' } })
    assert.equal(step1.reqKey, 'key-1', `${mode}: Attempt 1 mints key A`)
    assert.equal(step1.confirmDuplicate, false)
    assert.equal(step1.polled, false)
    assert.equal(keyFor.sig, '', `${mode}: pre-pane 502 discards key A`)

    // Step 2: Retry (confirm_duplicate=true) fails post-pane 502 -> key B minted and preserved.
    const step2 = await submitAttempt({ confirmDuplicate: true }, { code: 'unknown', extra: { workspace: 'w9', pane: 'w9:p1', stage: 'start_agent' } })
    assert.equal(step2.reqKey, 'key-2', `${mode}: Retry mints fresh key B`)
    assert.equal(step2.confirmDuplicate, true)
    assert.equal(step2.polled, true)
    assert.deepEqual(step2.checkedKeys, ['key-2', 'key-2'])
    assert.equal(uncertainRec.noPane, undefined)

    // Step 3: Check again polls with key B and preserves key B.
    const checkAgainKeys = []
    const recheck = await reconcileUncertainNewAgent({
      maxAttempts: 2,
      delayMs: 0,
      sleep: async () => {},
      check: async () => {
        checkAgainKeys.push(uncertainRec.key)
        return { status: 'uncertain' }
      },
    })
    assert.equal(recheck.outcome, 'unknown')
    assert.deepEqual(checkAgainKeys, ['key-2', 'key-2'], `${mode}: Check again uses key B`)

    // Step 4: Normal Start / Fork (without confirm_duplicate) MUST reuse key B, NOT mint key C!
    const confirmDuplicate4 = Boolean(uncertainRec?.noPane)
    assert.equal(confirmDuplicate4, false)
    const body4 = { ...baseBody }
    const reqKey4 = keyOf(newAgentRequestSig(body4, sessionPrefix))
    assert.equal(reqKey4, 'key-2', `${mode}: normal Start/Fork after post-pane 502 must reuse key B instead of minting key C`)
  }
}

// 1c. Tmux fork open payload: normal fork omits session_id (no extra display-message SSH probe);
//     reconciled/uncertain path includes session_id for verification.
{
  const normalOpen = buildForkTmuxOpen({ tmux: 'proj-abcde', tmux_session_id: '$7', tmux_socket: '' }, false)
  assert.equal(normalOpen.kind, 'tmux')
  assert.equal(normalOpen.name, 'proj-abcde')
  assert.equal('session_id' in normalOpen, false, 'normal tmux fork must omit session_id so it does not trigger display-message probe')
  assert.equal(normalOpen.tmux_socket, '')

  const checkedOpen = buildForkTmuxOpen({ tmux: 'proj-abcde', tmux_session_id: '$7', tmux_socket: 'sockA' }, true)
  assert.equal(checkedOpen.kind, 'tmux')
  assert.equal(checkedOpen.name, 'proj-abcde')
  assert.equal(checkedOpen.session_id, '$7', 'reconciled tmux fork must pass session_id for verification')
  assert.equal(checkedOpen.tmux_socket, 'sockA')
}

// 1d. Codex fork-at-turn toast policy: never claim rewound when rewound is false or omitted.
{
  const t1 = resolveCodexForkToasts({ kind: 'codex', rewindRequested: true, rewindAlike: true, rewindClear: false, rewound: false, named: false })
  assert.deepEqual(t1, [{ key: 'fork.notRewound', error: true }], 'rewound=false must warn notRewound and never claim rewoundAlike/leftInTerminal')

  const t2 = resolveCodexForkToasts({ kind: 'codex', rewindRequested: true, rewindAlike: true, rewindClear: false, rewound: undefined })
  assert.deepEqual(t2, [{ key: 'fork.notRewound', error: true }], 'omitted rewound when rewind was requested must fail closed to notRewound')

  const t3 = resolveCodexForkToasts({ kind: 'codex', rewindRequested: false, rewound: false })
  assert.deepEqual(t3, [{ key: 'fork.notRewound', error: true }], 'explicit server rewound=false always warns even on dup-check')

  const t4 = resolveCodexForkToasts({ kind: 'codex', rewindRequested: true, rewindAlike: true, rewindClear: true, rewound: true, named: true })
  assert.deepEqual(t4, [{ key: 'fork.rewoundAlike', error: true }], 'confirmed rewound=true with alike shows rewoundAlike')

  const t5 = resolveCodexForkToasts({ kind: 'codex', rewindRequested: true, rewindAlike: false, rewindClear: false, rewound: true, named: true })
  assert.deepEqual(t5, [{ key: 'fork.leftInTerminal', error: false }], 'confirmed rewound=true with !clear shows leftInTerminal')

  const t6 = resolveCodexForkToasts({ kind: 'codex', rewindRequested: true, rewindAlike: false, rewindClear: true, rewound: true, named: true })
  assert.deepEqual(t6, [], 'confirmed clean rewind shows no warning toast')

  const t7 = resolveCodexForkToasts({ kind: 'codex', rewindRequested: true, rewindAlike: false, rewindClear: true, rewound: true, rewoundCleared: false, named: true })
  assert.deepEqual(t7, [{ key: 'fork.leftInTerminal', error: false }], 'rewound=true with rewoundCleared=false must show leftInTerminal even when clear was requested')
  const ops = readFileSync(new URL('../src/terminal/agentOps.tsx', import.meta.url), 'utf8')
  assert.match(
    ops,
    /leftInTerm = !!rw && r\.rewound_cleared === false && first\.trim\(\) === \(rewind\?\.text \?\? ''\)\.trim\(\)/,
    'words changed in the fork dialog must be kept when the original stays in the terminal input',
  )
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

// 6b. Reconciliation: status='uncertain' (live snapshot failed) retries and resolves to unknown (keeps Check again, never clears guard)
{
  let calls = 0
  const outcome = await reconcileUncertainNewAgent({
    maxAttempts: 3,
    delayMs: 0,
    sleep: async () => {},
    check: async () => {
      calls++
      return { status: 'uncertain' }
    },
  })
  assert.equal(calls, 3, 'uncertain retries across attempts')
  assert.equal(outcome.outcome, 'unknown')
}

// 6c. Devin draft resolution: uses server-returned prompt when prompt_sent === false,
//     ignoring current dialog input on reconciled checks (cross-tab / post-refresh safety).
{
  assert.equal(
    resolveNewAgentDraft({
      kind: 'devin',
      resume: '',
      fork: false,
      dialogFirst: 'prompt B typed in new tab',
      promptSent: false,
      returnedPrompt: 'prompt A from original launch',
      fromCheck: true,
      fromDupCheck: true,
    }),
    'prompt A from original launch',
    'must restore original Devin prompt from server instead of current dialog input',
  )
  assert.equal(
    resolveNewAgentDraft({
      kind: 'devin',
      resume: '',
      fork: false,
      dialogFirst: '',
      promptSent: false,
      returnedPrompt: 'prompt A from original launch',
      fromCheck: true,
      fromDupCheck: true,
    }),
    'prompt A from original launch',
    'must restore original Devin prompt even when current dialog input is blank',
  )
  assert.equal(
    resolveNewAgentDraft({
      kind: 'devin',
      resume: '',
      fork: false,
      dialogFirst: 'prompt B typed in new tab',
      promptSent: false,
      returnedPrompt: undefined,
      fromCheck: true,
      fromDupCheck: true,
    }),
    '',
    'must never substitute dialog input on reconciled check when server omitted prompt',
  )
  assert.equal(
    resolveNewAgentDraft({
      kind: 'devin',
      resume: '',
      fork: false,
      dialogFirst: 'prompt A',
      promptSent: true,
      returnedPrompt: undefined,
      fromCheck: false,
    }),
    '',
    'delivered Devin prompt leaves composer draft empty',
  )
  assert.equal(
    resolveNewAgentDraft({
      kind: 'codex',
      resume: '',
      fork: false,
      dialogFirst: 'new tab text',
      fromCheck: true,
      fromDupCheck: true,
    }),
    '',
    'cross-launch 409 check must not inject new dialog text into prior non-Devin agent',
  )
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
assert.match(dialogSrc, /resolveNewAgentDraft\(/, 'NewAgentDialog must use resolveNewAgentDraft for Devin prompt recovery')
assert.doesNotMatch(
  dialogSrc,
  /keyFor\.sig = ''\s*\n\s*setUncertainRec\(\{/,
  'NewAgentDialog must preserve keyFor.sig while launch outcome remains uncertain so Start replays the original key',
)

// 7b. ForkDialog (agentOps.tsx) must offer Check again, View agent list, and Start anyway on 409 recent_uncertain
assert.match(agentOpsSrc, /err\.code === 'recent_uncertain'/, 'ForkDialog must handle server 409 recent_uncertain')
assert.match(agentOpsSrc, /confirm_duplicate:\s*true/, 'ForkDialog must support confirm_duplicate: true')
assert.match(agentOpsSrc, /\/api\/sessions\/\$\{.*\}\/agents\/check/, 'ForkDialog must support rechecking via /agents/check')
assert.match(agentOpsSrc, /newAgent\.checkAgain/, 'ForkDialog must offer Check again')
assert.match(agentOpsSrc, /newAgent\.viewList/, 'ForkDialog must offer View agent list')
assert.match(agentOpsSrc, /newAgent\.startAnyway/, 'ForkDialog must offer Start anyway')
assert.match(agentOpsSrc, /buildForkTmuxOpen\(/, 'ForkDialog must use buildForkTmuxOpen so normal tmux forks omit session_id')
assert.match(agentOpsSrc, /shouldPreserveNewAgentKey\(/, 'ForkDialog must use shouldPreserveNewAgentKey to discard keys on definite failure')
assert.match(agentOpsSrc, /err\.code === 'gone'/, 'ForkDialog must handle 410 gone on replayed 200')
assert.match(dialogSrc, /shouldPreserveNewAgentKey\(/, 'NewAgentDialog must use shouldPreserveNewAgentKey to discard keys on definite failure')
assert.match(dialogSrc, /err\.code === 'gone'/, 'NewAgentDialog must handle 410 gone on replayed 200')
assert.match(agentsChatSrc, /<ForkDialog[\s\S]*?onViewList=/, 'AgentsChat must pass onViewList to ForkDialog for phone/tablet/desktop')
assert.match(agentsChatSrc, /resolveCodexForkToasts\(/, 'AgentsChat must use resolveCodexForkToasts for Codex rewind warnings')
assert.match(i18nSrc, /'fork\.notRewound':\s*'[^']*没有回退到所选那一轮[^']*仍含后面的轮次[^']*重新分叉/, 'zh-CN fork.notRewound must clearly warn later turns remain and suggest re-forking')
assert.match(i18nSrc, /'fork\.notRewound':\s*'[^']*not rewound to the selected turn[^']*later turns[^']*fork again/, 'en fork.notRewound must clearly warn later turns remain and suggest re-forking')

// 8. Bilingual i18n keys, list action, duplicate warning, and narrow-screen wrap CSS
for (const key of [
  'newAgent.checking',
  'newAgent.viewList',
  'newAgent.checkAgain',
  'newAgent.herdrCreateTimeout',
  'newAgent.dupWarn',
  'newAgent.startAnyway',
  'newAgent.paneGone',
  'newAgent.devinPromptDraft',
  'newAgent.devinPromptManual',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
  assert.equal(matches?.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
}
assert.match(dialogSrc, /isPrePaneUnknownNewAgentError\(/, 'NewAgentDialog must detect pre-pane unknown errors without polling /agents/check')
assert.match(dialogSrc, /uncertainRec\.noPane/, 'NewAgentDialog must offer Retry instead of Check again when no pane ID exists')
assert.match(dialogSrc, /t\('common\.retry'\)/, 'NewAgentDialog must render Retry button for pre-pane timeout')
assert.match(agentOpsSrc, /isPrePaneUnknownNewAgentError\(/, 'ForkDialog must detect pre-pane unknown errors without polling /agents/check')
assert.match(agentOpsSrc, /uncertainRec\.noPane/, 'ForkDialog must offer Retry instead of Check again when no pane ID exists')
assert.match(dialogSrc, /\/api\/sessions\/\$\{.*\}\/agents\/check/, 'NewAgentDialog must reconcile via /agents/check')
assert.match(dialogSrc, /newAgent\.viewList/, 'NewAgentDialog must provide an entry to view the agent list')
assert.match(dialogSrc, /newAgent\.dupWarn/, 'NewAgentDialog must warn before duplicate start')
assert.match(termCss, /\.new-agent-uncertain-acts\s*\{[^}]*flex-wrap:\s*wrap;/, 'uncertain action buttons must wrap cleanly on narrow screens')

console.log('newAgent reconciliation & anti-duplicate: all tests passed')
