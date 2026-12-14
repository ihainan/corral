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

  // Review #23: picked resolution must match exact pick.key and pick.inst before falling back to session+pane,
  // and URL address must carry inst for exited rows and parse both standalone exited session IDs and inst.
  assert.match(
    agentsChatSrc,
    /const picked = pick\s*\?\s*\(pick\.key \? entries\.find\(\(e\) => e\.key === pick\.key\) : undefined\)/,
    'AgentsChat must resolve picked by exact pick.key before session+pane (#23)',
  )
  assert.match(
    agentsChatSrc,
    /if \(inst\) q\.set\('inst', inst\)/,
    'AgentsChat chatAddress must include inst query param for exited rows (#23)',
  )
  assert.match(
    agentsChatSrc,
    /exited:\[0-9\]\+:/,
    'AgentsChat readPick must accept standalone exited session IDs across refresh (#23)',
  )
  assert.match(
    agentsChatSrc,
    /const isExitedRow = isStandaloneExited \|\| \(exitedAgentsOn && !!cur\.row\?\.a\.exited\)/,
    'AgentsChat must treat both standalone and historical exited rows as exited (#23)',
  )
  assert.match(
    agentsChatSrc,
    /if \(e\.s\.standalone_exited \|\| e\.row\?\.a\.exited\) return null/,
    'AgentsChat forkOf must return null for exited rows (#23)',
  )
  assert.match(
    agentsChatSrc,
    /!isExitedRow && convo\.bind\?\.agent === 'claude' && convo\.bind\.session/,
    'AgentsChat must disable onRewindAt for exited rows (#23)',
  )

  // Review #24: all exited rows must disable useConversation, clear stale entries/bind,
  // skip keptConvoState overlay, and skip mobile prefetch.
  assert.match(
    agentsChatSrc,
    /useConversation\(isExitedRow \? '' : sid, active && !isExitedRow, isExitedRow \? undefined : cur\.pane/,
    'AgentsChat must disable useConversation for all exited rows (#23/#24)',
  )
  assert.match(
    agentsChatSrc,
    /status: 'none' as const, failing: false, entries: \[\], bind: undefined/,
    'AgentsChat must clear stale entries and bind when viewing an exited row (#24)',
  )
  assert.match(
    agentsChatSrc,
    /!r\.lost && !r\.a\.exited && !e\.s\.standalone_exited && \(r\.status === 'blocked' \|\| r\.status === 'done'\)/,
    'AgentsChat mobile prefetch must skip exited and standalone exited rows (#24)',
  )
  assert.match(
    agentsChatSrc,
    /\(exitedAbnormalDone \|\| exitedRowDone\) && !convo\.failing && \(convo\.status === 'none' \|\| convo\.status === 'ready'\)/,
    'AgentsChat must not auto-mark live exited rows seen when conversation fetch failed (#24)',
  )

  // Review N15: /api/exited-agents must be decoupled from /api/sessions (no Promise.all)
  // and skipped when CORRAL_EXITED_AGENTS is off.
  assert.doesNotMatch(
    agentsSrc,
    /Promise\.all\(\[\s*api<SessionInfo\[\]>\('GET', '\/api\/sessions'/,
    'agents.ts must not couple /api/sessions with /api/exited-agents via Promise.all (N15)',
  )
  assert.match(
    agentsSrc,
    /if \(exitedAgentsEnabledFlag === false\) return/,
    'agents.ts must skip /api/exited-agents when disabled via bootstrap (N15)',
  )
  const appSrc = readFileSync(new URL('../src/app.tsx', import.meta.url), 'utf8')
  assert.match(
    appSrc,
    /setExitedAgentsEnabled\(!!b\.exited_agents\)/,
    'app.tsx must propagate bootstrap exited_agents flag to agents.ts (N15)',
  )

  console.log('alma2 exited agents tests: all passed')
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
