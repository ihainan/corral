import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpile(relPath, stubs = {}) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(full, 'utf8')
  let out = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  for (const [spec, url] of Object.entries(stubs)) {
    out = out.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return 'data:text/javascript;base64,' + Buffer.from(out).toString('base64')
}

async function main() {
  const interruptMod = await import(transpile('../src/terminal/interruptDraft.ts'))
  const sideStateMod = await import(transpile('../src/terminal/sideState.ts'))
  const agentOrderMod = await import(transpile('../src/terminal/agentOrder.ts'))

  const { classifyConvoExit, isExitedTurn } = interruptMod
  const { reconcileAgentStatus } = sideStateMod
  const { todoReasonOf, buildAgentGroups } = agentOrderMod

  // 1. classifyConvoExit: normal exit (/exit, Goodbye!) vs abnormal exit (exit code, signal, crash).
  assert.deepEqual(
    classifyConvoExit([{ seq: 1, role: 'user', ts: '2026-12-14T10:00:00Z', parts: [{ kind: 'text', text: '/exit' }] }]),
    { exited: true, abnormal: false, at: Date.parse('2026-12-14T10:00:00Z') },
  )
  assert.deepEqual(
    classifyConvoExit([{ seq: 2, role: 'note', ts: '2026-12-14T10:01:00Z', parts: [{ kind: 'text', text: 'Goodbye!' }] }]),
    { exited: true, abnormal: false, at: Date.parse('2026-12-14T10:01:00Z') },
  )
  assert.deepEqual(
    classifyConvoExit([{ seq: 3, role: 'note', ts: '2026-12-14T10:02:00Z', parts: [{ kind: 'text', text: 'Process exited with code 137' }] }]),
    { exited: true, abnormal: true, reason: 'exit_code:137', at: Date.parse('2026-12-14T10:02:00Z') },
  )
  assert.deepEqual(
    classifyConvoExit([{ seq: 4, role: 'note', ts: '2026-12-14T10:03:00Z', parts: [{ kind: 'text', text: 'Killed by signal SIGKILL' }] }]),
    { exited: true, abnormal: true, reason: 'exit_signal:SIGKILL', at: Date.parse('2026-12-14T10:03:00Z') },
  )
  assert.equal(isExitedTurn([{ seq: 5, role: 'assistant', parts: [{ kind: 'text', text: 'All done' }] }]), false)

  // 2. reconcileAgentStatus: normal exit leaves Needs you immediately; explicitly marked-unread
  //    normal exit re-enters Needs you; abnormal exit stays in Needs you until seen.
  const normalRec = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: 1000,
    herdrExited: true,
    herdrExitAbnormal: false,
  })
  assert.equal(normalRec.sideStatus, 'idle')
  assert.equal(normalRec.exited, true)
  assert.equal(normalRec.exitAbnormal, false)

  const normalUnreadRec = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrSince: 1000,
    herdrExited: true,
    herdrExitAbnormal: false,
  })
  assert.equal(normalUnreadRec.sideStatus, 'done')
  assert.equal(normalUnreadRec.exited, true)
  assert.equal(normalUnreadRec.exitAbnormal, false)

  const abnUnseen = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrSince: 2000,
    herdrExited: true,
    herdrExitAbnormal: true,
  })
  assert.equal(abnUnseen.sideStatus, 'done')
  assert.equal(abnUnseen.exited, true)
  assert.equal(abnUnseen.exitAbnormal, true)

  const abnSeen = reconcileAgentStatus({
    herdrStatus: 'idle',
    herdrRawStatus: 'idle',
    herdrSince: 2000,
    herdrExited: true,
    herdrExitAbnormal: true,
  })
  assert.equal(abnSeen.sideStatus, 'idle')
  assert.equal(abnSeen.exited, true)
  assert.equal(abnSeen.exitAbnormal, true)

  // 3. todoReasonOf & buildAgentGroups:
  //    - normal exited agent -> idle group (NOT in Needs you)
  //    - unseen abnormal exited agent -> Needs you (todo) with Error tag
  //    - seen abnormal exited agent -> idle group (leaves Needs you)
  const normalRow = {
    key: 's1:p1', title: 'Normal exit', where: 'proj', status: 'idle', liveStatus: 'idle',
    exited: true, exitAbnormal: false, since: 1000, current: false, onPick: () => {},
  }
  const abnUnseenRow = {
    key: 's1:p2', title: 'Crashed agent', where: 'proj', status: 'done', liveStatus: 'done',
    exited: true, exitAbnormal: true, failed: 'exit_code:1', since: 2000, current: false, onPick: () => {},
  }
  const abnSeenRow = {
    key: 's1:p3', title: 'Viewed crash', where: 'proj', status: 'idle', liveStatus: 'idle',
    exited: true, exitAbnormal: true, since: 3000, current: false, onPick: () => {},
  }

  assert.deepEqual(todoReasonOf(abnUnseenRow), { key: 'convo.reason.error', tone: 'failed' })
  assert.equal(todoReasonOf(normalRow), null)
  assert.equal(todoReasonOf(abnSeenRow), null)

  const groups = buildAgentGroups([normalRow, abnUnseenRow, abnSeenRow], { group: 'status', sort: 'recent' })
  const todo = groups.find((g) => g.kind === 'todo')
  const idle = groups.find((g) => g.kind === 'idle')
  assert.deepEqual(todo?.rows.map((r) => r.key), ['s1:p2'])
  assert.deepEqual(idle?.rows.map((r) => r.key).sort(), ['s1:p1', 's1:p3'])

  // 4. Review #3: Opening a backend abnormal exit MUST keep viewStatus='done'
  //    until POST .../seen transitions backend status to 'idle', so /seen is
  //    actually sent and Error does not reappear upon switching away.
  const abnViewingBeforeSeen = reconcileAgentStatus({
    herdrStatus: 'done',
    herdrRawStatus: 'done',
    herdrExited: true,
    herdrExitAbnormal: true,
    abnormalExitSeen: false,
    convoLive: false,
  })
  assert.equal(abnViewingBeforeSeen.viewStatus, 'done')
  assert.equal(abnViewingBeforeSeen.sideStatus, 'done')

  const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
  assert.match(
    agentsChatSrc,
    /const exitedAgentsOn = !!sessionCtx\.boot\?\.exited_agents/,
    'AgentsChat must gate exited-agent list behavior behind boot.exited_agents',
  )
  assert.match(
    agentsChatSrc,
    /exited:\s*exitedAgentsOn\s*\?\s*\(rec\.exited \|\| undefined\)\s*:\s*undefined/,
    'AgentsChat must omit exited row badges when boot.exited_agents is off',
  )
  assert.match(
    agentsChatSrc,
    /abnormalExitSeen:\s*exitedAgentsOn\s*\?\s*\(!row\.a\.exited\s*\?\s*true\s*:\s*row\.a\.status === 'idle'\)\s*:\s*undefined/,
    'AgentsChat must gate abnormalExitSeen behind exitedAgentsOn and not flip viewStatus before /seen fires',
  )
  assert.match(
    agentsChatSrc,
    /const exitedAbnormalDone = exitedAgentsOn && !!\(row\?\.a\.exited && row\.a\.exit_abnormal && row\.a\.status === 'done'\)/,
    'AgentsChat must gate exitedAbnormalDone behind exitedAgentsOn',
  )
  assert.match(
    agentsChatSrc,
    /instance_id:\s*instanceId/,
    'AgentsChat must send instance_id with /seen requests',
  )
  assert.match(
    agentsChatSrc,
    /\/api\/exited-agents\/seen/,
    'AgentsChat must support /api/exited-agents/seen for standalone exited rows',
  )
  assert.match(
    agentsChatSrc,
    /\/api\/exited-agents\/unread/,
    'AgentsChat must support /api/exited-agents/unread for standalone exited rows',
  )

  // Review #3: agents.ts must deduplicate by composite (host_id, instance_id), not bare instance_id.
  const agentsSrc = readFileSync(new URL('../src/terminal/agents.ts', import.meta.url), 'utf8')
  assert.match(
    agentsSrc,
    /seenInstances\.add\(`\$\{s\.host_id\}\|\$\{a\.instance_id\}`\)/,
    'agents.ts must key seenInstances by host_id|instance_id (#3)',
  )
  assert.match(
    agentsSrc,
    /const dedupKey = `\$\{item\.host_id\}\|\$\{instId\}`/,
    'agents.ts must deduplicate standaloneExited by host_id|instance_id (#3)',
  )

  // Review #6: /unread requests must carry round so server can validate and advance round.
  assert.match(
    agentsChatSrc,
    /round:\s*r\.a\.round\s*\?\?\s*0/,
    'AgentsChat must send round with /unread requests (#6)',
  )

  // Review #23: picked resolution must match exact pick.key first (distinguishing exited #1 vs live #2 on same pane).
  assert.match(
    agentsChatSrc,
    /const picked = pick\s*\?\s*\(pick\.key \? entries\.find\(\(e\) => e\.key === pick\.key\) : undefined\)/,
    'AgentsChat must resolve picked by exact pick.key before session+pane (#23)',
  )

  // Review #24: standalone exited rows must NOT invoke live useConversation fetches,
  // and live exited rows must NOT auto-mark-seen while convo.failing is true.
  assert.match(
    agentsChatSrc,
    /useConversation\(isStandaloneExited \? '' : sid, active && !isStandaloneExited/,
    'AgentsChat must disable useConversation for standalone exited rows (#24)',
  )
  assert.match(
    agentsChatSrc,
    /\(exitedAbnormalDone \|\| exitedRowDone\) && !convo\.failing && \(convo\.status === 'none' \|\| convo\.status === 'ready'\)/,
    'AgentsChat must not auto-mark live exited rows seen when conversation fetch failed (#24)',
  )

  console.log('alma2 exited agents tests: all passed')
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
