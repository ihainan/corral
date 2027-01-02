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

  // Case-insensitive trailing mux suffix stripping
  assert.deepEqual(sessionName.stripTrailingMuxSuffix('dev-box · ACP', 'acp'), { stripped: 'dev-box', matched: true })
  assert.deepEqual(sessionName.stripTrailingMuxSuffix('dev-box · acp', 'acp'), { stripped: 'dev-box', matched: true })
  assert.deepEqual(sessionName.stripTrailingMuxSuffix('dev-box · main · herdr', 'herdr'), { stripped: 'dev-box · main', matched: true })
  assert.deepEqual(sessionName.stripTrailingMuxSuffix('dev-box · Refactor', 'acp'), { stripped: 'dev-box · Refactor', matched: false })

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
  // Reason-only unavailability (agy_acp_available omitted/undefined) must still report unavailable
  assert.deepEqual(
    newAgentPolicy.resolveAgyAcpAvailability({
      launchInfo: { agy_acp_reason: 'corrald_outdated' },
      host: null,
    }),
    { available: false, reason: 'corrald_outdated' },
  )
  assert.deepEqual(
    newAgentPolicy.resolveAgyAcpAvailability({
      launchInfo: { preflight: { dir_ok: true, backend_ok: true, agy_acp_reason: 'agy_not_installed' } },
      host: null,
    }),
    { available: false, reason: 'agy_not_installed' },
  )
  assert.deepEqual(
    newAgentPolicy.resolveAgyAcpAvailability({
      launchInfo: null,
      host: { agy_acp_reason: 'corrald_needs_consent' },
    }),
    { available: false, reason: 'corrald_needs_consent' },
  )

  for (const reason of ['corrald_not_running', 'corrald_outdated', 'corrald_needs_consent', 'corrald_admin_disabled', 'agy_not_installed', 'agy_acp_unsupported', '']) {
    const key = newAgentPolicy.agyAcpReasonI18nKey(reason)
    assert.equal(i18nMod.hasKey(key), true, `missing i18n key ${key} for reason "${reason}"`)
  }

  // In-place corrald setup CTA action mapping
  assert.equal(newAgentPolicy.agyCorraldSetupActionForReason('corrald_not_running'), 'enable')
  assert.equal(newAgentPolicy.agyCorraldSetupActionForReason('corrald_outdated'), 'update')
  assert.equal(newAgentPolicy.agyCorraldSetupActionForReason('corrald_needs_consent'), 'consent')
  assert.equal(newAgentPolicy.agyCorraldSetupActionForReason('corrald_admin_disabled'), null)
  assert.equal(newAgentPolicy.agyCorraldSetupActionForReason('agy_not_installed'), null)
  assert.equal(newAgentPolicy.agyCorraldSetupActionForReason('agy_acp_unsupported'), null)
  assert.equal(newAgentPolicy.agyCorraldSetupCtaI18nKey('enable'), 'newAgent.agyAcpCta.enableCorrald')
  assert.equal(newAgentPolicy.agyCorraldSetupCtaI18nKey('update'), 'newAgent.agyAcpCta.updateCorrald')
  assert.equal(newAgentPolicy.agyCorraldSetupCtaI18nKey('consent'), 'newAgent.agyAcpCta.consentCorrald')

  // R3-#7: Pure-ACP host eligibility (agy installed, no herdr/tmux, corrald not yet enabled)
  assert.equal(
    newAgentPolicy.isHostAcpEntryEligible({
      agy_acp_available: true,
      capabilities: { agents: { agy: 'installed' } },
    }),
    true,
  )
  assert.equal(
    newAgentPolicy.isHostAcpEntryEligible({
      agy_acp_available: false,
      agy_acp_reason: 'corrald_not_running',
      capabilities: { agents: { agy: 'installed' } },
    }),
    true,
    'host with agy installed and corrald_not_running must be eligible to enter draft form and enable corrald',
  )
  assert.equal(
    newAgentPolicy.isHostAcpEntryEligible({
      agy_acp_available: false,
      agy_acp_reason: 'corrald_needs_consent',
      capabilities: { agents: {} },
    }),
    true,
  )
  assert.equal(
    newAgentPolicy.isHostAcpEntryEligible({
      agy_acp_available: false,
      agy_acp_reason: 'corrald_not_running',
      capabilities: { agents: { agy: 'missing' } },
    }),
    false,
    'host with missing agy must not be treated as ACP-eligible',
  )
  assert.equal(
    newAgentPolicy.isHostAcpEntryEligible({
      agy_acp_available: false,
      agy_acp_reason: 'corrald_admin_disabled',
      capabilities: { agents: { agy: 'installed' } },
    }),
    false,
    'host with corrald_admin_disabled must not be treated as ACP-eligible',
  )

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
  assert.match(cardSrc, /f\.fieldKind !== 'boolean'/, 'Boolean checkbox fields must not duplicate title header')
  assert.match(cardSrc, /acp-form-field-err/, 'Form card must render inline validation error hint')
  assert.match(cardSrc, /acp-form-field-hint/, 'Form card must render inline required field hint')
}

// ============================================================================
// 5. Bidirectional Conversion Eligibility & Atomic Tab Migration
// ============================================================================
{
  // ACP -> terminal requires a committed non-zero UUID sessionId
  const acpNoSid = agyConvertLogic.evaluateAgyModeConversion({ persistence: 'acp', agent: 'agy', sessionId: '' })
  assert.equal(acpNoSid.visible, true)
  assert.equal(acpNoSid.enabled, false)
  assert.equal(acpNoSid.targetMode, 'terminal')
  assert.equal(acpNoSid.reasonKey, 'convo.acp.convertNeedsFirstTurn')

  const acpZeroSid = agyConvertLogic.evaluateAgyModeConversion({
    persistence: 'acp',
    agent: 'agy',
    sessionId: '00000000-0000-0000-0000-000000000000',
  })
  assert.equal(acpZeroSid.enabled, false)
  assert.equal(acpZeroSid.targetMode, 'terminal')

  const acpBadSid = agyConvertLogic.evaluateAgyModeConversion({
    persistence: 'acp',
    agent: 'agy',
    sessionId: 'not-a-uuid',
  })
  assert.equal(acpBadSid.enabled, false)

  assert.deepEqual(
    agyConvertLogic.evaluateAgyModeConversion({
      persistence: 'acp',
      agent: 'agy',
      sessionId: '11111111-2222-3333-4444-555566667777',
    }),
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

  // Terminal agy with reason-only host unavailability is disabled & exposes rawReason for corrald CTA
  const hostReasonOnly = agyConvertLogic.evaluateAgyModeConversion({
    persistence: 'herdr',
    agent: 'agy',
    sessionId: '11111111-2222-3333-4444-555566667777',
    hostAcpReason: 'corrald_outdated',
  })
  assert.equal(hostReasonOnly.visible, true)
  assert.equal(hostReasonOnly.enabled, false)
  assert.equal(hostReasonOnly.reasonKey, 'newAgent.agyAcpReason.corraldOutdated')
  assert.equal(hostReasonOnly.rawReason, 'corrald_outdated')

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
// 6. Desktop UI/UX Redesign, Dual-Theme & Regression Guardrails
// ============================================================================
{
  const newAgentSrc = readSrc('terminal/newAgent.tsx')
  const convoSrc = readSrc('terminal/Conversation.tsx')
  const agentsChatSrc = readSrc('pages/AgentsChat.tsx')
  const convertDlgSrc = readSrc('terminal/AgyAcpConvertDialog.tsx')
  const termCss = readSrc('styles/terminal.css')
  const i18nSrc = readSrc('i18n.ts')

  // 3-zone borderless draft canvas + unified Two-Level Split-Chamber Harness + Model Picker
  assert.doesNotMatch(
    newAgentSrc,
    /new-agent-draft-brands/,
    'NewAgentDraftPane must not render legacy full-width 5-tab .new-agent-draft-brands bar',
  )
  assert.match(newAgentSrc, /className="new-agent-draft-top"/, 'Must render Zone 1 borderless top execution bar')
  assert.match(newAgentSrc, /className="new-agent-draft-bottom"/, 'Must render conditional feedback strip below card')
  assert.match(newAgentSrc, /<NewAgentHarnessModelPicker/, 'Draft toolbar must mount unified NewAgentHarnessModelPicker')
  assert.match(newAgentSrc, /id="new-agent-history-btn"/, 'Must render top-right History button')
  assert.match(newAgentSrc, /id="new-agent-back-to-new-btn"/, 'History tab in draft mode must render 1-click back button')
  assert.match(newAgentSrc, /newAgent\.agySwitchToTerminal/, 'Unavailable ACP must show explicit switch action instead of silent fallback')
  assert.match(newAgentSrc, /newAgent\.targetHost/, 'ACP mode must switch top-left label to Host')
  assert.match(newAgentSrc, /newAgent\.permPill\./, 'Permissions pill must use self-explanatory permPill labels')
  assert.match(newAgentSrc, /newAgent\.wtInline\.mainCheckoutShort/, 'Branch chip fallback must use mainCheckoutShort instead of Local')
  assert.match(newAgentSrc, /newAgent\.draftModelDefault/, 'Modal/fallback model default key remains wired')
  assert.match(newAgentSrc, /newAgent\.draftEffortDefault/, 'Modal/fallback effort default key remains wired')
  assert.match(newAgentSrc, /AgyCorraldSetupDialog/, 'newAgent must lazy-load AgyCorraldSetupDialog for in-place helper daemon setup')
  const pickerSrc = readSrc('terminal/NewAgentHarnessModelPicker.tsx')
  assert.match(pickerSrc, /id="new-agent-model-select"/, 'Unified picker trigger must keep id="new-agent-model-select"')
  assert.match(pickerSrc, /new-agent-hm-runtime-row/, 'Unified picker footer must render AGY runtime selector')
  assert.match(pickerSrc, /new-agent-hm-effort-row/, 'Unified picker footer must render inline Thinking/Effort selector')
  assert.match(pickerSrc, /newAgent\.runtimePrefix/, 'Runtime selector must use self-explanatory runtimePrefix label')
  assert.match(pickerSrc, /newAgent\.thinkingPrefix/, 'Effort selector must use self-explanatory thinkingPrefix label')
  assert.match(pickerSrc, /data-harness=\{kind\}/, 'Unified picker trigger must expose data-harness')
  assert.match(pickerSrc, /data-installed-count=\{installedCount\}/, 'Unified picker trigger must expose data-installed-count')
  assert.match(pickerSrc, /searchGroups\.find\(\(g\) => !g\.missing\)\?\.hits\[0\]/, 'P1-03: Search Enter must skip missing harnesses')
  assert.doesNotMatch(pickerSrc, /new-agent-hm-model-ic/, 'Closed single-chamber trigger pill must render single harness icon without colliding ModelGlyph')
  assert.match(pickerSrc, /agyTransport === 'acp' && !acpAvailability\.available && acpUnavailableText/, 'ACP unavailable banner must only render when agyTransport is acp')
  assert.match(pickerSrc, /new-agent-hm-sheet/, 'Unified picker must support narrow mobile two-step bottom sheet')
  assert.match(newAgentSrc, /effortVisible=\{effortState\.visible\}/, 'P1-01: Effort selector must wire effortState.visible into unified picker (including Devin)')
  assert.match(newAgentSrc, /pendingCommit\.hostId > 0 && sessHostId > 0 \? pendingCommit\.hostId === sessHostId/, 'P1-02: preserveModelOnKindCommitRef must match by hostId across ACP aux session switch')
  assert.match(newAgentSrc, /const isStillMounted = \(\) => mountedRef\.current && authGen\(\) === startAuthGen/, 'P1-04: model fetch must always finalize hmCatalogs[oldKey] when mounted even after harness switch')
  assert.match(newAgentSrc, /wtResolvedData\.reason !== 'timeout' && wtResolvedData\.reason !== 'oldgit'/, 'P1-06: wtExplicitNoRepo must exclude transient timeout and oldgit')
  assert.match(newAgentSrc, /new-agent-wt-pop is-portaled/, 'P1-07: draft worktree popover must portal with viewport clamping')
  assert.match(newAgentSrc, /maxHeight:\s*wtPopPos\.maxHeight/, 'R2-P1-07: portaled worktree popover must apply directional maxHeight')
  assert.match(newAgentSrc, /maxHeight:\s*Math\.max\(120,\s*spaceAbove - 6\)/, 'R2-P1-07: upward worktree popover must clamp maxHeight to spaceAbove')
  assert.match(newAgentSrc, /if \(pendingCommit !== null\) preserveModelOnKindCommitRef\.current = null/, 'R2-P1-02: preserveModelOnKindCommitRef must be single-use and cleared unconditionally on first transition')
  assert.match(newAgentSrc, /effortChoice:\s*effortChoiceInvalid \? '' : effortChoice/, 'R2-P1-01: submit-time resolveNewAgentLaunchParams must guard against invalid/disabled effortChoice')
  assert.match(newAgentSrc, /if \(effortChoiceInvalid\) \{\s*setEffortChoice\(''\)/, 'R2-P1-01: async effort invalidation effect must clear stale effortChoice')
  assert.doesNotMatch(termCss, /\.new-agent-draft-wt-wrap \.new-agent-wt-pop\s*\{\s*left:\s*auto;\s*right:\s*0;/, 'P1-07: broken mobile right:0 override must be removed')
  assert.match(
    newAgentSrc,
    /handleCorraldSetupReady[\s\S]{0,300}setAcpHostId\(readyHostId\)[\s\S]{0,80}setAgyTransport\('acp'\)[\s\S]{0,200}await api<Host\[\]>\('GET', '\/api\/hosts'\)/,
    'R3-#6: handleCorraldSetupReady must commit readyHostId & acp synchronously before async /api/hosts refresh',
  )
  assert.match(newAgentSrc, /isHostAcpEntryEligible/, 'R3-#7: hasAcpEligibleHost must use isHostAcpEntryEligible')
  assert.match(newAgentSrc, /const draftSavedHostId =[\s\S]{0,160}acpHostId > 0\s*\?\s*acpHostId/, 'R3-#4: onDraftChange must preserve missing ACP acpHostId across multiple tab switches')
  assert.match(newAgentSrc, /if \(isAgyAcpLaunch\)\s*\{\s*if \(hostId > 0\) lastKindAutoHostRef\.current = hostId\s*return\s*\}/, 'P1-13: ACP host switch must not auto-switch kind away from agy')
  assert.match(newAgentSrc, /acpHostMissing/, 'P1-15: deleted restored ACP host must not silently fall back to another host')
  assert.match(newAgentSrc, /otherHostHasAcp/, 'P1-16: pure-ACP host must remain reachable when current terminal host lacks ACP')
  assert.match(newAgentSrc, /retrySameKey:\s*true/, 'P1-7: uncertain ACP Retry must reuse idempotency key')

  // In-place AgyCorraldSetupDialog uses CorraldConsentAlert, CorraldScopeAlert & safe recovery/rollback checks
  const setupDlgSrc = readSrc('terminal/AgyCorraldSetupDialog.tsx')
  assert.match(setupDlgSrc, /CorraldConsentAlert/)
  assert.match(setupDlgSrc, /CorraldScopeAlert/)
  assert.match(setupDlgSrc, /resumeHostCorrald/)
  assert.match(setupDlgSrc, /retryHostCorrald/, 'R3-#8: must recover lost/incompatible states via retryHostCorrald')
  assert.match(setupDlgSrc, /updateHostCorrald/)
  assert.match(setupDlgSrc, /installHostCorrald/)
  assert.match(setupDlgSrc, /shouldPollCorrald/)
  assert.match(setupDlgSrc, /model\.updateFailure/, 'R3-#9: must detect updateFailure rollback and not falsely report ready')
  assert.match(setupDlgSrc, /next\.op\.state === 'done'/, 'R3-#9: must require op.state === done when op is present')
  assert.match(setupDlgSrc, /s\.state === 'lost' \|\| s\.state === 'incompatible'/, 'R3-#8: must handle lost/incompatible on initial load')
  assert.match(setupDlgSrc, /s\.state === 'stopped' && !hasScope/, 'R3-#8: must handle stopped via updateHostCorrald')

  // AgentsChat attaches observed sessions on ACP -> Terminal open & wires in-place corrald setup
  assert.match(agentsChatSrc, /AgyCorraldSetupDialog/, 'AgentsChat must lazy-load AgyCorraldSetupDialog')
  assert.match(agentsChatSrc, /res\.session_id\.startsWith\('obs_'\)[\s\S]{0,200}\/attach/, 'P1-6: convertAgyMode must attach observed sessions before navigating to /t')

  // Conversation.tsx buildq regex invariants & ACP polish
  assert.match(convoSrc, /else if \(list\.length === 0 && !convo\.older && pending\.length === 0\)/)
  assert.match(convoSrc, /const switchToTerminal = canTermView && !splitShown \? \(\) => showTermView\(true\) : onShowTerminal/)
  assert.doesNotMatch(convoSrc, /convo-bar-acp-term/, 'ACP top bar must not render duplicate long terminal button')
  assert.match(convoSrc, /convo\.acp\.generating/, 'AcpLivePreview must render generating row when streaming starts empty')
  assert.doesNotMatch(convoSrc, /className="convo-acp-live"[^>]*aria-live="polite"/, 'Streaming markdown container must not use continuous aria-live=polite')
  assert.match(convoSrc, /convo\.acp\.authManualHint/, 'Auth card must show ssh/agy login guidance when conversion is disabled')

  // AgentsChat.tsx draft plumbing, deduplicated ACP menu, partial-failure handling
  assert.match(agentsChatSrc, /agyTransport:\s*ask\?\.agyTransport/, 'openDraftTab must propagate ask.agyTransport')
  assert.match(agentsChatSrc, /acp_closed_resume_sid/, 'convertAgyMode must handle partial-failure acp_closed_resume_sid')
  assert.match(agentsChatSrc, /rollback_failed/, 'convertAgyMode must handle rollback_failed')

  // AgyAcpConvertDialog displays turnActive
  assert.match(convertDlgSrc, /details\.turnActive/, 'AgyAcpConvertDialog must display active turn status')
  assert.match(convertDlgSrc, /convo\.acp\.busyTurnActive/)

  // Dual-theme CSS bugfixes & truncation fixes
  assert.doesNotMatch(termCss, /var\(--danger-text\)/, 'terminal.css must not use undefined --danger-text')
  assert.match(termCss, /\.acp-convert-warn\s*\{[^}]*var\(--warn\)[^}]*var\(--surface\)/, '.acp-convert-warn must use global --warn and --surface tokens')
  assert.doesNotMatch(termCss, /\.new-agent-send-hint\s*\{[^}]*opacity:\s*0\.78/, '.new-agent-send-hint must not dim with opacity 0.78')
  assert.match(termCss, /\.new-agent-dir-field\s*\{[^}]*flex:\s*1 1 0%/)
  assert.match(termCss, /\.new-agent-dir-wt-trigger\s*\{[^}]*flex:\s*0 0 auto/)

  // Overclaiming copy scrubbed
  assert.doesNotMatch(i18nSrc, /完整无截断/, 'i18n.ts must not overclaim 完整无截断')
  assert.doesNotMatch(i18nSrc, /随时无损|无损转换/, 'i18n.ts must not overclaim lossless/随时无损 conversion')
}

// ============================================================================
// 7. Required corrald Scope & ACP i18n Keys in both zh & en
// ============================================================================
{
  const requiredKeys = [
    'corrald.scope.reads:agy-acp',
    'corrald.scope.egress:agy-acp',
    'newAgent.targetHost',
    'newAgent.draftMore',
    'newAgent.draftModelDefault',
    'newAgent.draftEffortDefault',
    'newAgent.draftAgyModeDefault',
    'newAgent.runtimePrefix',
    'newAgent.runtimeVal.terminal',
    'newAgent.runtimeVal.acp',
    'newAgent.thinkingPrefix',
    'newAgent.thinkingValDefault',
    'newAgent.permPill.default',
    'newAgent.permPill.accept-edits',
    'newAgent.permPill.auto',
    'newAgent.permPill.plan',
    'newAgent.wtInline.mainCheckoutShort',
    'newAgent.wtInline.newWorktreeShort',
    'newAgent.hmSearchPlaceholder',
    'newAgent.hmHarnessHeading',
    'newAgent.hmModelsHeading',
    'newAgent.hmFollowHost',
    'newAgent.hmFollowHostSub',
    'newAgent.hmDefaultTag',
    'newAgent.hmCustomModel',
    'newAgent.hmUseCustomSearch',
    'newAgent.hmChooseHarness',
    'newAgent.hmNotInstalled',
    'newAgent.hmNotInstalledTag',
    'newAgent.hmApplyCustom',
    'newAgent.hmBackToNew',
    'newAgent.hmPickerLabel',
    'newAgent.hmNoResults',
    'newAgent.hmDefaultShort',
    'newAgent.acpHostDeleted',
    'newAgent.agyAcpOtherHostsHint',
    'newAgent.agyAcpCta.enableCorrald',
    'newAgent.agyAcpCta.updateCorrald',
    'newAgent.agyAcpCta.consentCorrald',
    'corrald.acpSetupReady',
    'corrald.unavailableForHost',
    'corrald.updatingTitle',
    'newAgent.agyRunModeHeading',
    'newAgent.agyRunModePill.terminal',
    'newAgent.agyRunModePill.acp',
    'newAgent.agyRunModeDefaultTag',
    'newAgent.agyRunModeDesc.terminal',
    'newAgent.agyRunModeDesc.acp',
    'newAgent.agySandboxSub',
    'newAgent.agyRunModeFoot',
    'newAgent.agyAcpNoSandboxHint',
    'newAgent.agySwitchToTerminal',
    'newAgent.agyTransport',
    'newAgent.agyTransport.terminal',
    'newAgent.agyTransport.acp',
    'newAgent.agyAcpSandbox',
    'convo.convertToTerminalAndOpen',
    'convo.acp.headerPillConvertTip',
    'convo.acp.convertToTerminal',
    'convo.acp.convertToAcp',
    'convo.acp.convertNeedsFirstTurn',
    'convo.acp.convertPartialResume',
    'convo.acp.convertRollbackFailed',
    'convo.acp.busyConvertWarning',
    'convo.acp.busyTurnActive',
    'convo.acp.generating',
    'convo.acp.authRequiredTitle',
    'convo.acp.authManualHint',
    'convo.acp.convertForLogin',
    'convo.acp.retryAuth',
    'permHook.agyAcp.allowOnce',
    'permHook.agyAcp.allowAlways',
    'permHook.agyAcp.rejectOnce',
    'permHook.agyAcp.submitForm',
    'permHook.agyAcp.decline',
    'permHook.agyAcp.requiredHint',
    'permHook.agyAcp.numRange',
  ]
  for (const lang of ['zh-CN', 'en']) {
    i18nMod.setLang(lang)
    for (const k of requiredKeys) {
      assert.equal(i18nMod.hasKey(k), true, `missing i18n key ${k}`)
      const val = i18nMod.t(k)
      assert.ok(val && val !== k, `${lang} translation for ${k} must be non-empty`)
    }
    assert.notEqual(
      i18nMod.t('newAgent.permPill.default'),
      'CLI default',
      `${lang} newAgent.permPill.default must never say "CLI default"`,
    )
    assert.notEqual(
      i18nMod.t('newAgent.draftAgyModeDefault'),
      'CLI default',
      `${lang} newAgent.draftAgyModeDefault must never say "CLI default"`,
    )
  }

  // Smart same-brand icon dedup checks in newAgentPolicy
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('claude', 'claude'), false)
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('devin', 'devin'), false)
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('agy', 'gemini'), true)
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('agy', 'claude'), true)
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('codex', 'openai'), true)
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('opencode', 'deepseek'), true)
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('claude', 'zhipu'), true)
  assert.equal(newAgentPolicy.shouldShowDualModelGlyph('claude', undefined), false)

  // Official monochrome Devin symbol consistency (Devin_Symbol.svg, no fake teal or 7-hex Cognition logo)
  const agentIconsSrc = readSrc('terminal/agentIcons.tsx')
  const devinSvgSrc = readSrc('assets/llm-providers/devin-color.svg')
  assert.doesNotMatch(agentIconsSrc, /#1296A4/i, 'MARKS.devin must not use fake #1296A4 teal color')
  assert.match(agentIconsSrc, /devin:\s*\{\s*name:\s*'Devin',\s*vb:\s*'-4\.87 0 80 80'/, 'MARKS.devin must use centered monochrome Devin_Symbol.svg viewBox')
  assert.match(devinSvgSrc, /fill="currentColor"/, 'devin-color.svg must use monochrome fill="currentColor"')
  assert.match(devinSvgSrc, /viewBox="-4\.87 0 80 80"/, 'devin-color.svg must use centered viewBox="-4.87 0 80 80"')
  assert.doesNotMatch(devinSvgSrc, /#3969CA|#21C19A|#0294DE/i, 'devin-color.svg must not contain 3-color 7-hex Cognition logo')
}

console.log('agy acp ui unit tests: all passed')
