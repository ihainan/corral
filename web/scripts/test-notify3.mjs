import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTS(relPath) {
  const full = fileURLToPath(new URL(relPath, import.meta.url))
  const src = readFileSync(full, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

const askTextData = JSON.parse(
  readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8'),
)
const askTextSource = readFileSync(fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)), 'utf8')
const barSource = readFileSync(
  fileURLToPath(new URL('../src/terminal/WaitingSubagentsBar.tsx', import.meta.url)),
  'utf8',
)
const conversationSource = readFileSync(
  fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)),
  'utf8',
)
const inPageSource = readFileSync(
  fileURLToPath(new URL('../src/components/InPageAlerts.tsx', import.meta.url)),
  'utf8',
)
const terminalCss = readFileSync(
  fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)),
  'utf8',
)

// Transpile askText.ts in isolation by substituting its two local imports with
// askTextData.json and a stub getLang/t so we test the real module functions directly.
const askTextStandalone = askTextSource
  .replace("import { getLang, t } from '../i18n'", "let _lang: 'zh-CN' | 'en' = 'zh-CN'; const getLang = () => _lang; export const __setLang = (l: 'zh-CN' | 'en') => { _lang = l }; const t = (k: string) => k")
  .replace("import askTextData from './askTextData.json'", `const askTextData = ${JSON.stringify(askTextData)}`)
const { outputText: askTextJS } = ts.transpileModule(askTextStandalone, {
  compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
})
const askTextMod = await import(`data:text/javascript;base64,${Buffer.from(askTextJS).toString('base64')}`)
const waitingMod = await loadTS('../src/terminal/waitingSubagents.ts')
const suppressMod = await loadTS('../src/components/inPageAlertSuppress.ts')

// 1. Shared askTextData.json wait-kind copy in Chinese and English.
{
  const {
    normalizeWaitKind,
    waitKindLabel,
    subagentWaitingBannerText,
    subagentWaitingSummaryText,
  } = askTextMod

  assert.equal(normalizeWaitKind('approve'), 'approve')
  assert.equal(normalizeWaitKind('question'), 'question')
  assert.equal(normalizeWaitKind('plan'), 'plan')
  assert.equal(normalizeWaitKind('confirm'), 'confirm')
  assert.equal(normalizeWaitKind('relogin'), 'relogin')
  assert.equal(normalizeWaitKind('waiting'), 'waiting')
  assert.equal(normalizeWaitKind('unknown'), 'waiting')
  assert.equal(normalizeWaitKind(undefined), 'waiting')

  // Single sub-agent banner copy (matches design.txt example verbatim).
  assert.equal(
    subagentWaitingBannerText('WP2 下载按钮', 'approve', 'zh-CN'),
    '子智能体「WP2 下载按钮」在等你批准',
  )
  assert.equal(
    subagentWaitingBannerText('WP2 Download Button', 'approve', 'en'),
    'Subagent "WP2 Download Button" needs your approval',
  )
  assert.equal(
    subagentWaitingBannerText('设计评审', 'question', 'zh-CN'),
    '子智能体「设计评审」在等你回答',
  )
  assert.equal(
    subagentWaitingBannerText('Design Review', 'question', 'en'),
    'Subagent "Design Review" has a question for you',
  )
  assert.equal(
    subagentWaitingBannerText('迁移计划', 'plan', 'zh-CN'),
    '子智能体「迁移计划」有计划等你批准',
  )
  assert.equal(
    subagentWaitingBannerText('Migration', 'plan', 'en'),
    'Subagent "Migration" has a plan to approve',
  )
  assert.equal(
    subagentWaitingBannerText('新项目', 'confirm', 'zh-CN'),
    '子智能体「新项目」在等你确认',
  )
  assert.equal(
    subagentWaitingBannerText('New repo', 'confirm', 'en'),
    'Subagent "New repo" needs your confirmation',
  )
  assert.equal(
    subagentWaitingBannerText('Codex', 'relogin', 'zh-CN'),
    '子智能体「Codex」需要你重新登录',
  )
  assert.equal(
    subagentWaitingBannerText('Codex', 'relogin', 'en'),
    'Subagent "Codex" needs you to sign in',
  )
  assert.equal(
    subagentWaitingBannerText('助手', undefined, 'zh-CN'),
    '子智能体「助手」等你处理',
  )
  assert.equal(
    subagentWaitingBannerText('Worker', undefined, 'en'),
    'Subagent "Worker" needs you',
  )

  // Wait-kind labels match askTextData.json entries used by Go notify_text.go.
  for (const kind of ['approve', 'question', 'plan', 'confirm', 'relogin', 'waiting']) {
    assert.equal(waitKindLabel(kind, 'zh-CN'), askTextData.waitKinds[kind].zh)
    assert.equal(waitKindLabel(kind, 'en'), askTextData.waitKinds[kind].en)
  }

  // Merged multi-subagent summary copy (zh-CN and en).
  assert.equal(subagentWaitingSummaryText(['A', 'B'], 'zh-CN'), '2 个子智能体等你处理：A、B')
  assert.equal(subagentWaitingSummaryText(['A', 'B'], 'en'), '2 subagents need you: A, B')
  assert.equal(subagentWaitingSummaryText(['A', 'B', 'C'], 'zh-CN'), '3 个子智能体等你处理：A、B、C')
}

// 2. Waiting sub-agent lifecycle: appear, resume, session end/lost, multiple merge, unconfirmed excluded.
{
  const { selectWaitingConfirmedChildren, collectWaitingAlertTargets, isConfirmedLineageSource } = waitingMod
  const noop = () => {}

  for (const src of ['corral_spawn', 'metadata', 'tool_log', 'manual']) {
    assert.equal(isConfirmedLineageSource(src), true, `${src} is a confirmed lineage source`)
  }
  for (const bad of [undefined, '', 'window', 'heuristic', 'pending', 'rejected']) {
    assert.equal(isConfirmedLineageSource(bad), false, `${String(bad)} must not be treated as confirmed`)
  }

  // Initially working -> banner hidden.
  const childA = {
    key: 'h1:w1:p2',
    title: 'WP2 下载按钮',
    status: 'working',
    lost: false,
    lineageSource: 'metadata',
    waitKind: undefined,
    alertTargets: ['sess1\0w1:p2'],
    onPick: noop,
  }
  assert.deepEqual(selectWaitingConfirmedChildren([childA]), [])

  // Child A enters blocked -> banner appears immediately (no push delay).
  const childABlocked = { ...childA, status: 'blocked', waitKind: 'approve' }
  assert.equal(selectWaitingConfirmedChildren([childABlocked]).length, 1)

  // Unconfirmed child (missing or unknown lineageSource) is NOT shown even when blocked.
  const unconfirmed = {
    key: 'h1:w1:p9',
    title: 'Unconfirmed pane',
    status: 'blocked',
    lost: false,
    lineageSource: undefined,
    waitKind: 'approve',
    alertTargets: ['sess1\0w1:p9'],
    onPick: noop,
  }
  const rejectedSrc = { ...unconfirmed, key: 'h1:w1:p10', lineageSource: 'rejected' }
  assert.deepEqual(
    selectWaitingConfirmedChildren([childABlocked, unconfirmed, rejectedSrc]).map((x) => x.key),
    ['h1:w1:p2'],
    'only confirmed sub-agents appear in parent banner',
  )

  // Second confirmed child enters blocked -> merged (2 items).
  const childBBlocked = {
    key: 'h1:w1:p3',
    title: 'API 文档',
    status: 'blocked',
    lost: false,
    lineageSource: 'tool_log',
    waitKind: 'question',
    alertTargets: ['sess1\0w1:p3', 'sess2\0w1:p3'],
    onPick: noop,
  }
  const both = selectWaitingConfirmedChildren([childABlocked, childBBlocked])
  assert.deepEqual(both.map((x) => x.title), ['WP2 下载按钮', 'API 文档'])
  assert.deepEqual(collectWaitingAlertTargets(both), ['sess1\0w1:p2', 'sess1\0w1:p3', 'sess2\0w1:p3'])

  // Child A resumes working -> disappears immediately, leaving only Child B.
  const childAResumed = { ...childABlocked, status: 'working' }
  assert.deepEqual(
    selectWaitingConfirmedChildren([childAResumed, childBBlocked]).map((x) => x.key),
    ['h1:w1:p3'],
  )

  // Child B session ends (lost: true) or pane removed -> disappears immediately.
  assert.deepEqual(selectWaitingConfirmedChildren([childAResumed, { ...childBBlocked, lost: true }]), [])
  assert.deepEqual(selectWaitingConfirmedChildren([childAResumed]), [])
}

// 3. InPageAlerts deduplication when parent conversation displays the banner.
{
  const {
    agentAlertTargetKey,
    formatAgentTargetKey,
    setSuppressedAlertTargets,
    isAlertTargetSuppressed,
    onSuppressedAlertTargetsChange,
  } = suppressMod

  assert.equal(agentAlertTargetKey('/agents?s=sess1&pane=w1%3Ap2'), 'sess1\0w1:p2')
  assert.equal(agentAlertTargetKey('/t/sess1'), null)

  let notifications = 0
  const off = onSuppressedAlertTargetsChange(() => {
    notifications++
  })

  // Parent banner registers waiting child (sess1, w1:p2).
  setSuppressedAlertTargets('parent-1', [formatAgentTargetKey('sess1', 'w1:p2')])
  assert.equal(notifications, 1, 'registering suppressed targets notifies InPageAlerts to dismiss existing cards')
  assert.equal(isAlertTargetSuppressed('/agents?s=sess1&pane=w1%3Ap2'), true)
  assert.equal(isAlertTargetSuppressed('/agents?s=sess1&pane=w1%3Ap9'), false, 'unrelated pane is not suppressed')

  // Idempotent update does not fire spurious notifications.
  setSuppressedAlertTargets('parent-1', [formatAgentTargetKey('sess1', 'w1:p2')])
  assert.equal(notifications, 1)

  // Child resumes / user leaves parent -> suppression clears immediately.
  setSuppressedAlertTargets('parent-1', [])
  assert.equal(notifications, 2)
  assert.equal(isAlertTargetSuppressed('/agents?s=sess1&pane=w1%3Ap2'), false)
  off()
}

// 4. Component & responsive CSS contracts (390px phone hides split, >= 44px touch targets, no overflow, InPageAlerts dedup wired).
{
  assert.ok(
    barSource.includes('const showSplit = canSplit && !!onSplit'),
    'WaitingSubagentsBar must hide split button when canSplit is false (phone)',
  )
  assert.ok(
    barSource.includes("t('push.inpageOpen')") && barSource.includes("t('convo.split.withSub')"),
    'WaitingSubagentsBar must reuse existing Open and Split view labels',
  )
  assert.ok(
    barSource.includes('subagentWaitingBannerText') &&
      barSource.includes('subagentWaitingSummaryText') &&
      barSource.includes('waitKindLabel'),
    'WaitingSubagentsBar must use shared askText.ts helpers',
  )
  assert.ok(
    conversationSource.includes('const canSplitNow = !!lineageBar?.canSplit && (viewW === 0 || viewW >= SPLIT_MIN_W)'),
    'ConversationView must gate split capability on SPLIT_MIN_W (760px, excluding 390px phones)',
  )
  assert.ok(
    conversationSource.includes('setSuppressedAlertTargets(') &&
      conversationSource.includes('<WaitingSubagentsBar'),
    'ConversationView must mount WaitingSubagentsBar and register suppressed targets for InPageAlerts',
  )
  assert.ok(
    inPageSource.includes('isAlertTargetSuppressed(') &&
      inPageSource.includes('isAlertCoveredByTargets(') &&
      inPageSource.includes('onSuppressedAlertTargetsChange'),
    'InPageAlerts must suppress and dismiss alerts already shown in parent waiting-subagent banner',
  )
  assert.ok(
    /@media \(pointer: coarse\) \{ \.convo-subwait-btn \{[^}]*min-height:\s*44px[^}]*min-width:\s*44px/s.test(terminalCss),
    '.convo-subwait-btn must enforce >= 44px touch target on touch screens',
  )
  assert.ok(
    /\.convo-subwait-head\s*\{[^}]*min-height:\s*44px/s.test(terminalCss),
    '.convo-subwait-head must enforce >= 44px touch target',
  )
  assert.ok(
    /\.convo-subwait\s*\{[^}]*min-width:\s*0;\s*max-width:\s*100%/s.test(terminalCss),
    '.convo-subwait must prevent horizontal overflow on narrow screens',
  )
}

console.log('notify3 tests: ok')
