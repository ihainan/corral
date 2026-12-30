import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const webRoot = fileURLToPath(new URL('..', import.meta.url))
const readSrc = (rel) => readFileSync(join(webRoot, 'src', rel), 'utf8')

if (typeof globalThis.navigator === 'undefined') {
  globalThis.navigator = { language: 'zh-CN', platform: 'Linux' }
}

function toDataUrl(code) {
  return `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`
}

async function loadTs(rel, replacements = []) {
  let src = readSrc(rel)
  for (const [pat, rep] of replacements) src = src.replace(pat, rep)
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(toDataUrl(outputText))
}

const i18nMod = await loadTs('i18n.ts')
const i18nUrl = toDataUrl(
  ts.transpileModule(readSrc('i18n.ts'), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText,
)
const newAgentPolicyUrl = toDataUrl(
  ts.transpileModule(readSrc('terminal/newAgentPolicy.ts'), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText,
)

const newAgentPolicy = await import(newAgentPolicyUrl)
const draftTabPolicy = await loadTs('terminal/draftTabPolicy.ts')
const sessionName = await loadTs('terminal/sessionName.ts', [
  [/from ['"]\.\.\/i18n['"]/, `from '${i18nUrl}'`],
])
const observerDelta = await loadTs('terminal/observerDeltaLogic.ts')
const agyPermLogic = await loadTs('terminal/agyAcpPermLogic.ts')
const agyConvertLogic = await loadTs('terminal/agyAcpConvertLogic.ts', [
  [/from ['"]\.\/newAgentPolicy['"]/, `from '${newAgentPolicyUrl}'`],
])
const newAgentIntent = await loadTs('terminal/newAgentIntent.ts')

// ============================================================================
// 1. Phase 0 — Main Bundle Split (newAgentIntent.ts)
// ============================================================================
{
  const entryCallers = [
    'app.tsx',
    'palette.tsx',
    'terminal/HostProjectTree.tsx',
    'terminal/Conversation.tsx',
    'pages/AgentsChat.tsx',
  ]
  for (const rel of entryCallers) {
    const src = readSrc(rel)
    assert.doesNotMatch(
      src,
      /import\s+[\s\S]*?\s+from\s+['"][^'"]*\/newAgent['"]/,
      `${rel} must not statically import newAgent.tsx`,
    )
    assert.match(
      src,
      /from\s+['"][^'"]*newAgentIntent['"]/,
      `${rel} must import lightweight helpers/types from newAgentIntent`,
    )
  }

  const agentsChatSrc = readSrc('pages/AgentsChat.tsx')
  assert.match(
    agentsChatSrc,
    /const NewAgentDialog = lazyRetry\(\(\) => import\('\.\.\/terminal\/newAgent'\)/,
    'AgentsChat must dynamically lazy-load NewAgentDialog',
  )
  assert.match(
    agentsChatSrc,
    /const NewAgentDraftPane = lazyRetry\(\(\) => import\('\.\.\/terminal\/newAgent'\)/,
    'AgentsChat must dynamically lazy-load NewAgentDraftPane',
  )

  // Behavioral intent handoff
  const origWin = globalThis.window
  const events = []
  globalThis.window = { dispatchEvent: (ev) => events.push(ev.type) }
  try {
    newAgentIntent.clearNewAgentAsk()
    assert.equal(newAgentIntent.hasPendingNewAgentAsk(), false)
    newAgentIntent.askNewAgent({ hostId: 7, kind: 'agy', agyTransport: 'acp', dir: '/repo' })
    assert.equal(newAgentIntent.hasPendingNewAgentAsk(), true)
    assert.deepEqual(events, [newAgentIntent.NEW_AGENT])
    assert.deepEqual(newAgentIntent.takeNewAgentAsk(), {
      hostId: 7,
      kind: 'agy',
      agyTransport: 'acp',
      dir: '/repo',
    })
    assert.equal(newAgentIntent.hasPendingNewAgentAsk(), false)
    assert.equal(newAgentIntent.takeNewAgentAsk(), null)
  } finally {
    globalThis.window = origWin
  }
}

// ============================================================================
// 2. ACP Session Type, sessionName formatting, MuxBadge & /t exclusion
// ============================================================================
{
  const acpSessA = {
    id: 'obs_3_1111222233334444',
    host_id: 3,
    host_name: 'dev-box',
    state: 'running',
    created_at: 1000,
    viewers: 0,
    cols: 0,
    rows: 0,
    title: 'Antigravity',
    persistence: 'acp',
    mux_session: 'acp',
    observed: true,
  }
  const acpSessB = {
    ...acpSessA,
    id: 'obs_3_5555666677778888',
    display_name: 'Refactor',
  }

  assert.equal(sessionName.sessionMuxKind(acpSessA), 'acp')
  assert.equal(sessionName.sessionShortName(acpSessA), 'ACP')
  assert.equal(sessionName.sessionShortName(acpSessB), 'Refactor')

  // Must NOT duplicate "ACP · ACP"
  const partsA = sessionName.sessionOptionParts(acpSessA)
  assert.deepEqual(partsA, {
    mux: 'acp',
    host: 'dev-box',
    name: '',
    fullText: 'dev-box · ACP',
  })
  const partsB = sessionName.sessionOptionParts(acpSessB)
  assert.deepEqual(partsB, {
    mux: 'acp',
    host: 'dev-box',
    name: 'Refactor',
    fullText: 'dev-box · Refactor · ACP',
  })

  // Distinct ACP sessions on the same host never collide in groupKey or agentKey
  assert.equal(sessionName.sessionGroupKey(acpSessA), '3|acp|obs_3_1111222233334444')
  assert.equal(sessionName.sessionGroupKey(acpSessB), '3|acp|obs_3_5555666677778888')
  assert.notEqual(sessionName.agentKey(acpSessA, 'acp'), sessionName.agentKey(acpSessB, 'acp'))

  // Never listed on /t Terminal page even if observed=false
  const attachedOnly = observerDelta.filterAttachedTerminalSessions([
    acpSessA,
    { ...acpSessB, observed: false },
    { id: 'real-1', host_id: 3, host_name: 'dev-box', state: 'running', created_at: 1, viewers: 1, cols: 80, rows: 24, title: 'sh', persistence: 'herdr' },
  ])
  assert.deepEqual(attachedOnly.map((s) => s.id), ['real-1'])

  // MuxBadge renders uppercase ACP while keeping herdr/tmux lowercase
  const muxIconsSrc = readSrc('terminal/muxIcons.tsx')
  assert.match(muxIconsSrc, /kind === 'acp' \? 'ACP' : kind/)
  assert.match(muxIconsSrc, /if \(kind === 'acp'\)/)
}

// ============================================================================
// 3. New Session Dual-Mode Defaults & Availability Policy
// ============================================================================
{
  const fresh = draftTabPolicy.createFreshDraftState()
  assert.equal(fresh.agyTransport, 'terminal')
  assert.equal(fresh.agySandbox, false)
  assert.equal(fresh.agyAcpSandbox, true)

  const seededAcp = draftTabPolicy.createFreshDraftState({ agyTransport: 'acp', agyAcpSandbox: false })
  assert.equal(seededAcp.agyTransport, 'acp')
  assert.equal(seededAcp.agyAcpSandbox, false)
  assert.equal(seededAcp.agySandbox, false)

  assert.deepEqual(
    newAgentPolicy.resolveAgyAcpAvailability({
      launchInfo: { agy_acp_available: false, agy_acp_reason: 'corrald_outdated' },
      host: { agy_acp_available: true },
    }),
    { available: false, reason: 'corrald_outdated' },
  )
  assert.deepEqual(
    newAgentPolicy.resolveAgyAcpAvailability({
      launchInfo: null,
      host: { agy_acp_available: false, agy_acp_reason: 'agy_acp_unsupported' },
    }),
    { available: false, reason: 'agy_acp_unsupported' },
  )
  assert.deepEqual(
    newAgentPolicy.resolveAgyAcpAvailability({ launchInfo: null, host: null }),
    { available: true, reason: '' },
  )

  for (const reason of ['corrald_not_running', 'corrald_outdated', 'corrald_needs_consent', 'agy_not_installed', 'agy_acp_unsupported', '']) {
    const key = newAgentPolicy.agyAcpReasonI18nKey(reason)
    assert.equal(i18nMod.hasKey(key), true, `missing i18n key ${key} for reason "${reason}"`)
  }

  // Running ACP session is recognized by collectRunningAgentSessions for Resume dedup
  const runningMap = newAgentPolicy.collectRunningAgentSessions([
    {
      id: 'obs_3_abcd',
      host_id: 3,
      persistence: 'acp',
      meta: {
        t: 'herdr',
        workspaces: [{ agents: [{ pane_id: 'acp', agent: 'agy', session: '11111111-2222-3333-4444-555566667777' }] }],
      },
    },
  ])
  assert.equal(runningMap.get('11111111-2222-3333-4444-555566667777')?.pane, 'acp')
}

// ============================================================================
// 4. Structured Permission & Elicitation Logic (agy_acp)
// ============================================================================
{
  const permReq = {
    id: 'acpperm-1234',
    agent_kind: 'agy_acp',
    kind: 'permission',
    tool_name: 'run_command',
    tool_input: {
      name: 'run_command',
      title: 'Run shell command',
      command: 'rm -rf /tmp/foo',
      cwd: '/srv/app',
      sandbox_bypass: true,
      truncated: true,
      diff: '--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old\n+new',
    },
    permission_suggestions: [
      { option_id: 'opt_allow_1', name: 'Allow once', kind: 'allow_once' },
      { option_id: 'opt_allow_all', name: 'Always allow', kind: 'allow_always' },
      { option_id: 'opt_reject_1', name: 'Reject', kind: 'reject_once' },
      { option_id: 'opt_custom', name: 'Custom choice' },
    ],
    created_at_ms: 1,
    expires_at_ms: 0,
  }
  assert.equal(agyPermLogic.isAgyAcpPermissionRequest(permReq), true)
  assert.equal(agyPermLogic.isAgyAcpFormRequest(permReq), false)

  const pv = agyPermLogic.parseAgyAcpPermissionView(permReq)
  assert.equal(pv.toolName, 'run_command')
  assert.equal(pv.title, 'Run shell command')
  assert.equal(pv.command, 'rm -rf /tmp/foo')
  assert.equal(pv.sandboxBypass, true)
  assert.equal(pv.truncated, true)
  assert.equal(pv.allowDisabled, true, 'truncated payload must disable allow actions')
  assert.equal(pv.options.length, 4)

  i18nMod.setLang('zh-CN')
  assert.equal(agyPermLogic.localizeAgyAcpOptionLabel(pv.options[0], i18nMod.t), '仅允许本次')
  assert.equal(agyPermLogic.localizeAgyAcpOptionLabel(pv.options[1], i18nMod.t), '始终允许')
  assert.equal(agyPermLogic.localizeAgyAcpOptionLabel(pv.options[2], i18nMod.t), '拒绝本次')
  assert.equal(agyPermLogic.localizeAgyAcpOptionLabel(pv.options[3], i18nMod.t), 'Custom choice')
  assert.equal(agyPermLogic.isAgyAcpAllowOption(pv.options[0]), true)
  assert.equal(agyPermLogic.isAgyAcpRejectOption(pv.options[2]), true)

  // Elicitation form parsing, validation, and answers_map payload
  const formReq = {
    id: 'acpelicit-5678',
    agent_kind: 'agy_acp',
    kind: 'form',
    tool_name: 'elicitation',
    tool_input: {
      message: '请选择部署参数',
      requested_schema: {
        type: 'object',
        required: ['env', 'targets', 'replicas'],
        properties: {
          env: {
            title: '环境',
            oneOf: [
              { const: 'staging', title: '预发环境' },
              { const: 'prod', title: '生产环境' },
            ],
          },
          targets: {
            title: '目标服务',
            type: 'array',
            minItems: 1,
            maxItems: 2,
            items: { enum: ['api', 'worker', 'web'] },
          },
          replicas: {
            title: '副本数',
            type: 'integer',
            minimum: 1,
            maximum: 10,
          },
          dryRun: {
            title: '仅演练',
            type: 'boolean',
            default: true,
          },
          note: {
            title: '备注',
            type: 'string',
          },
        },
      },
    },
    created_at_ms: 1,
    expires_at_ms: 0,
  }
  assert.equal(agyPermLogic.isAgyAcpFormRequest(formReq), true)
  const fv = agyPermLogic.parseAgyAcpFormView(formReq)
  assert.ok(fv)
  assert.deepEqual(
    fv.fields.map((f) => [f.key, f.fieldKind, f.required]),
    [
      ['env', 'single_select', true],
      ['targets', 'multi_select', true],
      ['replicas', 'integer', true],
      ['dryRun', 'boolean', false],
      ['note', 'string', false],
    ],
  )
  const initVals = agyPermLogic.initialAgyAcpFormValues(fv.fields)
  assert.equal(initVals.dryRun, true)
  assert.equal(agyPermLogic.validateAgyAcpFormValues(fv.fields, initVals).valid, false)

  // Float rejected for integer field; > maxItems rejected for array field
  const badVals = { env: 'staging', targets: ['api', 'worker', 'web'], replicas: '2.5', dryRun: false, note: '' }
  const badRes = agyPermLogic.validateAgyAcpFormValues(fv.fields, badVals)
  assert.equal(badRes.valid, false)
  assert.deepEqual(badRes.invalidKeys.sort(), ['replicas', 'targets'])

  const goodVals = { env: 'staging', targets: ['api', 'web'], replicas: '3', dryRun: false, note: 'deploy' }
  assert.equal(agyPermLogic.validateAgyAcpFormValues(fv.fields, goodVals).valid, true)
  assert.deepEqual(agyPermLogic.buildAgyAcpAnswersMap(fv.fields, goodVals), {
    env: 'staging',
    targets: ['api', 'web'],
    replicas: 3,
    dryRun: false,
    note: 'deploy',
  })

  // Ensure agyAcpPermCard NEVER calls permission/release or offers moveToTerminal
  const cardSrc = readSrc('terminal/agyAcpPermCard.tsx')
  assert.doesNotMatch(cardSrc, /permission\/release/, 'ACP perm card must never call permission/release')
  assert.doesNotMatch(cardSrc, /moveToTerminal/, 'ACP perm card must never render Move to terminal')
}

// ============================================================================
// 5. Bidirectional Conversion Eligibility & Atomic Tab Migration
// ============================================================================
{
  // ACP -> terminal is always enabled when live
  assert.deepEqual(
    agyConvertLogic.evaluateAgyModeConversion({ persistence: 'acp', agent: 'agy' }),
    { visible: true, enabled: true, targetMode: 'terminal' },
  )
  // Terminal agy without Turn 1 committed UUID is disabled with tooltip
  const preTurn1 = agyConvertLogic.evaluateAgyModeConversion({
    persistence: 'herdr',
    agent: 'agy',
    sessionId: '00000000-0000-0000-0000-000000000000',
    hostAcpAvailable: true,
  })
  assert.equal(preTurn1.visible, true)
  assert.equal(preTurn1.enabled, false)
  assert.equal(preTurn1.reasonKey, 'convo.acp.convertNeedsFirstTurn')

  // Terminal agy with committed UUID -> ACP enabled
  assert.deepEqual(
    agyConvertLogic.evaluateAgyModeConversion({
      persistence: 'herdr',
      agent: 'agy',
      sessionId: '11111111-2222-3333-4444-555566667777',
      hostAcpAvailable: true,
    }),
    { visible: true, enabled: true, targetMode: 'acp' },
  )

  // Non-agy (Claude) -> hidden
  assert.deepEqual(
    agyConvertLogic.evaluateAgyModeConversion({
      persistence: 'herdr',
      agent: 'claude',
      sessionId: '11111111-2222-3333-4444-555566667777',
    }),
    { visible: false, enabled: false },
  )

  // Atomic tab migration preserves ID, position, pin state, split slot, and focus
  const ws = {
    focusedGroupId: 'g1',
    groups: [
      {
        id: 'g1',
        front: 't2',
        tabs: [
          { id: 't1', key: '3||%1', s: 's-herdr', pane: '%1', pinned: true },
          { id: 't2', key: '3|acp|obs_3_abc|acp', s: 'obs_3_abc', pane: 'acp', pinned: true },
          { id: 't3', key: '3||%3', s: 's-herdr', pane: '%3' },
        ],
      },
      {
        id: 'g2',
        front: 't4',
        tabs: [{ id: 't4', key: '3||%4', s: 's-herdr', pane: '%4', split: '3|acp|obs_3_abc|acp' }],
      },
    ],
  }
  const res = agyConvertLogic.migrateWorkspaceTabInPlace(ws, '3|acp|obs_3_abc|acp', {
    key: '3||%9',
    s: 's-herdr',
    pane: '%9',
  })
  assert.equal(res.changed, true)
  assert.equal(res.migratedTabId, 't2')
  assert.equal(res.state.focusedGroupId, 'g1')
  assert.equal(res.state.groups[0].front, 't2')
  assert.deepEqual(res.state.groups[0].tabs[1], {
    id: 't2',
    key: '3||%9',
    s: 's-herdr',
    pane: '%9',
    pinned: true,
  })
  assert.equal(res.state.groups[1].tabs[0].split, '3||%9')
}

// ============================================================================
// 6. Required corrald Scope & ACP i18n Keys in both zh & en
// ============================================================================
{
  const requiredKeys = [
    'corrald.scope.reads:agy-acp',
    'corrald.scope.egress:agy-acp',
    'newAgent.agyTransport',
    'newAgent.agyTransport.terminal',
    'newAgent.agyTransport.acp',
    'newAgent.agyAcpSandbox',
    'convo.convertToTerminalAndOpen',
    'convo.acp.convertToTerminal',
    'convo.acp.convertToAcp',
    'convo.acp.convertNeedsFirstTurn',
    'convo.acp.busyConvertWarning',
    'convo.acp.authRequiredTitle',
    'convo.acp.convertForLogin',
    'convo.acp.retryAuth',
    'permHook.agyAcp.allowOnce',
    'permHook.agyAcp.allowAlways',
    'permHook.agyAcp.rejectOnce',
    'permHook.agyAcp.submitForm',
    'permHook.agyAcp.decline',
  ]
  for (const lang of ['zh-CN', 'en']) {
    i18nMod.setLang(lang)
    for (const k of requiredKeys) {
      assert.equal(i18nMod.hasKey(k), true, `missing i18n key ${k}`)
      const val = i18nMod.t(k)
      assert.ok(val && val !== k, `${lang} translation for ${k} must be non-empty`)
    }
  }
}

console.log('agy acp ui unit tests: all passed')
