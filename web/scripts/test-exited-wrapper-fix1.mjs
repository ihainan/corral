import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpileToDataUrl(relPath, replacements = []) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  let src = readFileSync(full, 'utf8')
  for (const [pattern, rep] of replacements) src = src.replace(pattern, rep)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// 1. P1-12 & P1-新7: composerMultiline Flag-ON wrapper rules + Flag-OFF exact baseline b2267e81 parity.
{
  const sendTextUrl = transpileToDataUrl('../src/terminal/sendText.ts')
  const { planComposerSend, composerMultilineContext } = await import(
    transpileToDataUrl('../src/terminal/composerMultiline.ts', [[/['"]\.\/sendText['"]/, JSON.stringify(sendTextUrl)]])
  )

  // Flag ON (exitedAgentsEnabled: true): fail-closed on empty tmux focused_cmd, allow wrapper sh + verified fg agent.
  const emptyCmdWithAgentOn = composerMultilineContext({
    persistence: 'tmux',
    tmux: { t: 'tmux', focused_cmd: '', focused_agent: 'claude' },
    tmuxFresh: true,
    exitedAgentsEnabled: true,
  })
  assert.equal(
    planComposerSend('line 1\nline 2', true, true, emptyCmdWithAgentOn).needsConfirm,
    true,
    'P1-12 (Flag ON): tmux empty focused_cmd MUST require confirmation even if focused_agent is set',
  )

  const bareShOn = composerMultilineContext({
    persistence: 'tmux',
    tmux: { t: 'tmux', focused_cmd: 'sh', focused_agent: '' },
    tmuxFresh: true,
    exitedAgentsEnabled: true,
  })
  assert.equal(
    planComposerSend('line 1\nline 2', true, true, bareShOn).needsConfirm,
    true,
    'P1-12 (Flag ON): bare tmux sh without verified foreground agent MUST require confirmation',
  )

  const wrappedFgAgentOn = composerMultilineContext({
    persistence: 'tmux',
    tmux: { t: 'tmux', focused_cmd: 'sh', focused_agent: 'codex' },
    tmuxFresh: true,
    exitedAgentsEnabled: true,
  })
  assert.equal(
    planComposerSend('line 1\nline 2', true, true, wrappedFgAgentOn).needsConfirm,
    false,
    'P1-12 (Flag ON): tmux wrapper sh with verified foreground agent codex does not require confirmation',
  )

  // Flag OFF (default, exitedAgentsEnabled: false/omitted): MUST match baseline b2267e81 row-for-row!
  for (const tc of [
    { cmd: 'sh', agent: 'codex', wantConfirm: true },
    { cmd: '', agent: 'codex', wantConfirm: false },
    { cmd: 'codex', agent: '', wantConfirm: false },
    { cmd: 'node', agent: '', wantConfirm: true },
    { cmd: 'sh', agent: '', wantConfirm: true },
  ]) {
    const ctxOff = composerMultilineContext({
      persistence: 'tmux',
      tmux: { t: 'tmux', focused_cmd: tc.cmd, focused_agent: tc.agent },
      tmuxFresh: true,
      exitedAgentsEnabled: false,
    })
    assert.equal(
      planComposerSend('line 1\nline 2', true, true, ctxOff).needsConfirm,
      tc.wantConfirm,
      `P1-新7 (Flag OFF baseline): cmd=${JSON.stringify(tc.cmd)} agent=${JSON.stringify(tc.agent)} must have needsConfirm=${tc.wantConfirm}`,
    )
  }
}

// 2. N2: reconcileAgentStatus must treat backend herdrExited=true, herdrExitAbnormal=false as authoritative,
//    never OR-merging stale conversation log convoExitAbnormal=true onto it.
{
  const i18nStub = `data:text/javascript;base64,${Buffer.from('export const t = (k) => k;').toString('base64')}`
  const apiStub = `data:text/javascript;base64,${Buffer.from('export {};').toString('base64')}`
  const agentOrderUrl = transpileToDataUrl('../src/terminal/agentOrder.ts', [
    [/['"]\.\.\/api['"]/g, JSON.stringify(apiStub)],
  ])
  const { reconcileAgentStatus } = await import(
    transpileToDataUrl('../src/terminal/sideState.ts', [
      [/['"]\.\.\/i18n['"]/g, JSON.stringify(i18nStub)],
      [/['"]\.\.\/api['"]/g, JSON.stringify(apiStub)],
      [/['"]\.\/agentOrder['"]/g, JSON.stringify(agentOrderUrl)],
    ])
  )

  const res = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: 1700000000000,
    herdrExited: true,
    herdrExitAbnormal: false,
    convoLive: true,
    convoExited: true,
    convoExitAbnormal: true,
    tmux: true,
  })
  assert.equal(res.exited, true)
  assert.equal(res.exitAbnormal, false, 'N2: backend herdrExitAbnormal=false must NOT be overridden by stale convoExitAbnormal=true')
  assert.equal(res.sideStatus, 'idle')
  assert.equal(res.viewStatus, 'idle')

  const resAbn = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrSince: 1700000000000,
    herdrExited: true,
    herdrExitAbnormal: true,
    convoLive: true,
    convoExited: false,
    convoExitAbnormal: false,
    tmux: true,
  })
  assert.equal(resAbn.exited, true)
  assert.equal(resAbn.exitAbnormal, true)
  assert.equal(resAbn.sideStatus, 'done')
}

// 3. N1 (Flag-OFF parity) & N3 (SIGBUS=135 + visible unknown exit reasons in both zh-CN and en).
{
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

  // N1: exitUnknown is strictly gated by exitedAgentsOn in AgentsChat.tsx and consumed via agent.exitUnknown in Conversation.tsx.
  assert.match(agentsChatSrc, /const exitUnknown = exitedAgentsOn && !!reconciled\.exited/, 'N1: exitUnknown must be gated by exitedAgentsOn')
  assert.match(convoSrc, /const exitedUnknown = !!agent\.exitUnknown/, 'N1: Conversation.tsx must derive exitedUnknown strictly from agent.exitUnknown')

  // N3: SIGBUS (signal 7 -> exit_code 135) must be mapped in EXIT_CODE_SIGNAL_NAMES.
  assert.match(convoSrc, /7:\s*'SIGBUS'/, 'N3: EXIT_CODE_SIGNAL_NAMES must include 7: SIGBUS (exit code 135)')
  assert.match(convoSrc, /unknownExitWhy\(agent\.exitUnknownReason\)/, 'N3: unknown exit reason must be rendered visibly in Conversation.tsx')

  // N3 & P2-新1: Verify all unknown exit reason & fast-exit i18n keys exist in BOTH zh-CN and en.
  const newAgentSrc = readFileSync(fileURLToPath(new URL('../src/terminal/newAgent.tsx', import.meta.url)), 'utf8')
  assert.match(newAgentSrc, /if \(r\.unconfirmed\)/, 'P2-新1: newAgent.tsx must handle r.unconfirmed without clearing uncertainRec')
  assert.match(newAgentSrc, /if \(r\.exited\)/, 'P2-新1: newAgent.tsx must handle r.exited without trying to open a vanished session')
  for (const key of [
    'agents.exitedUnknownSendWithReason',
    'convo.status.exitedUnknownWithReason',
    'convo.exitUnknownReason.fast_exit',
    'convo.exitUnknownReason.npm_launcher',
    'convo.exitUnknownReason.unverified_body',
    'convo.exitUnknownReason.survivors',
    'convo.exitUnknownReason.wrapper_invalidated',
    'convo.exitUnknownReason.default',
    'newAgent.exitedFast',
    'newAgent.exitedAbnormal',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) || []
    assert.equal(matches.length, 2, `N3: i18n key ${key} must exist in both zh-CN and en (found ${matches.length})`)
  }
}

console.log('test-exited-wrapper-fix1: ok')
