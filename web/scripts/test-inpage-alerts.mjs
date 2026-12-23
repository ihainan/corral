import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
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

const logicMod = await loadTS('../src/components/inPageAlertsLogic.ts')
const suppressMod = await loadTS('../src/components/inPageAlertSuppress.ts')
const anchorMod = await loadTS('../src/components/inPageAlertAnchor.ts', [
  ["import { onNavigate } from '../router'", 'const onNavigate = () => () => {}'],
])
const inPageSource = readFileSync(
  fileURLToPath(new URL('../src/components/InPageAlerts.tsx', import.meta.url)),
  'utf8',
)
const agentsSource = readFileSync(
  fileURLToPath(new URL('../src/terminal/agents.ts', import.meta.url)),
  'utf8',
)
const appCssSource = readFileSync(
  fileURLToPath(new URL('../src/styles/app.css', import.meta.url)),
  'utf8',
)

// 1. Alert classification: handled/session_ended/quiet suppressed (silent ACK), needs/failed/done shown.
{
  const { classifyInPageAlert } = logicMod

  assert.equal(classifyInPageAlert({ title: '已完成：WP2', kind: 'done' }), 'done')
  assert.equal(classifyInPageAlert({ title: '已完成：WP2', kind: 'done', quiet: true }), 'done')
  assert.equal(classifyInPageAlert({ title: '已处理：WP2', kind: 'handled', quiet: true }), 'suppress')
  assert.equal(classifyInPageAlert({ title: '会话已结束：WP2', kind: 'session_ended', quiet: true }), 'suppress')
  assert.equal(classifyInPageAlert({ title: '任意静默消息', quiet: true }), 'suppress')
  // Title fallback when kind is absent (e.g. older server payload)
  assert.equal(classifyInPageAlert({ title: '已完成：重构接口' }), 'done')
  assert.equal(classifyInPageAlert({ title: 'Done: Refactor API' }), 'done')
  assert.equal(classifyInPageAlert({ title: '已处理：A' }), 'suppress')
  assert.equal(classifyInPageAlert({ title: 'Handled: A' }), 'suppress')
  assert.equal(classifyInPageAlert({ title: '会话已结束：A' }), 'suppress')
  assert.equal(classifyInPageAlert({ title: 'Session ended: A' }), 'suppress')

  // Needs you & failed are displayed.
  assert.equal(classifyInPageAlert({ title: '需要批准：WP2', kind: 'needs' }), 'needs')
  assert.equal(classifyInPageAlert({ title: '出错停止：Codex 任务', kind: 'failed' }), 'failed')
  assert.equal(classifyInPageAlert({ title: '需要回答：数据库迁移' }), 'needs')
  assert.equal(classifyInPageAlert({ title: '出错停止：构建失败' }), 'failed')
  assert.equal(classifyInPageAlert({ title: 'Stopped with an error: Build' }), 'failed')
  assert.equal(classifyInPageAlert({ title: '3 个任务在等你', kind: 'needs' }), 'needs')

  // Test push passes through so OS notification delivery can be verified.
  assert.equal(classifyInPageAlert({ title: 'Corral 测试通知', kind: 'test' }), 'passthrough')
  assert.equal(classifyInPageAlert({ title: 'Corral test notification' }), 'passthrough')
}

// 2. Card text, host extraction, tooltip formatting, and lang localization.
{
  const {
    extractTaskName,
    extractAlertHost,
    parseAlertBodyContext,
    formatStatusLabel,
    formatRelativeTime,
    formatParentLabel,
    formatCardText,
    formatPillLabel,
    formatPillTooltip,
    resolveAlertText,
    resolveAlertFields,
    evaluateInPageAlert,
    evaluateSwipeDismiss,
    computeSwipeOffset,
    createDismissedAlertMemory,
  } = logicMod

  assert.equal(extractTaskName('需要批准：WP2 下载按钮'), 'WP2 下载按钮')
  assert.equal(extractTaskName('Approval needed: WP2 Button'), 'WP2 Button')
  assert.equal(extractTaskName('出错停止：编译任务'), '编译任务')
  assert.equal(extractTaskName('Stopped with an error: Build'), 'Build')
  assert.equal(extractTaskName('子智能体需要批准：API 文档'), 'API 文档')

  // Status labels in zh-CN and en
  assert.equal(formatStatusLabel('needs', 'zh-CN'), '需要你')
  assert.equal(formatStatusLabel('failed', 'zh-CN'), '出错停止')
  assert.equal(formatStatusLabel('done', 'zh-CN'), '已完成')
  assert.equal(formatStatusLabel('needs', 'en'), 'Needs you')
  assert.equal(formatStatusLabel('failed', 'en'), 'Stopped with an error')
  assert.equal(formatStatusLabel('done', 'en'), 'Done')

  // Host extraction from structured context lines
  assert.equal(
    extractAlertHost('Claude Code 要运行命令：go test ./...\nClaude Code · prod-gpu-01 · Acme-Blog', '修复登录跳转'),
    'prod-gpu-01',
  )
  assert.equal(
    extractAlertHost('Codex 要运行命令：npm test\n由「主任务」派出 · Codex · gpu-02', 'WP2 下载按钮'),
    'gpu-02',
  )
  assert.equal(
    extractAlertHost("Started by 'Main' · Claude Code · dev-box", 'API docs'),
    'dev-box',
  )
  assert.equal(extractAlertHost('Claude Code · dev-box', 'WP2'), 'dev-box')
  assert.equal(extractAlertHost('运行 npm test\ndev-box · Claude Code', 'WP2'), 'dev-box')
  assert.equal(extractAlertHost('Command finished\nprod-web-02', 'deploy'), 'prod-web-02')
  assert.equal(extractAlertHost('rate limit', 'Codex'), '')
  assert.equal(extractAlertHost('', 'WP2'), '')
  // Host identical to task name is not duplicated
  assert.equal(extractAlertHost('Claude Code · dev-box', 'dev-box'), '')

  // Rich card formatting (legacy body extraction fallback, zh-CN & en)
  const tNow = 1_733_110_120_000
  assert.deepEqual(
    formatCardText('需要批准：WP2 下载按钮', '运行 npm test\nClaude Code · gpu-01 · corral', 'needs', 'zh-CN'),
    {
      status: '需要你',
      time: '',
      task: 'WP2 下载按钮',
      host: 'gpu-01',
      agent: 'Claude Code',
      parent: '',
      parentLabel: '',
      metaLine: 'gpu-01 · Claude Code',
      statusMetaLine: '需要你 · gpu-01 · Claude Code',
      detail: '运行 npm test',
    },
  )
  assert.deepEqual(
    formatCardText('Done: Acme-Common-Skills 公共服务化', 'Claude Code · node-03', 'done', 'zh-CN'),
    {
      status: '已完成',
      time: '',
      task: 'Acme-Common-Skills 公共服务化',
      host: 'node-03',
      agent: 'Claude Code',
      parent: '',
      parentLabel: '',
      metaLine: 'node-03 · Claude Code',
      statusMetaLine: '已完成 · node-03 · Claude Code',
      detail: '',
    },
  )
  assert.deepEqual(
    formatCardText('Done: Acme-Common-Skills 公共服务化', 'Claude Code · node-03', 'done', 'en'),
    {
      status: 'Done',
      time: '',
      task: 'Acme-Common-Skills 公共服务化',
      host: 'node-03',
      agent: 'Claude Code',
      parent: '',
      parentLabel: '',
      metaLine: 'node-03 · Claude Code',
      statusMetaLine: 'Done · node-03 · Claude Code',
      detail: '',
    },
  )
  assert.deepEqual(
    formatCardText('Stopped with an error: Build pipeline', 'rate limit', 'failed', 'en', 'ci-runner-1'),
    {
      status: 'Stopped with an error',
      time: '',
      task: 'Build pipeline',
      host: 'ci-runner-1',
      agent: '',
      parent: '',
      parentLabel: '',
      metaLine: 'ci-runner-1',
      statusMetaLine: 'Stopped with an error · ci-runner-1',
      detail: 'rate limit',
    },
  )
  assert.deepEqual(
    formatCardText('3 个任务在等你', '', 'needs', 'zh-CN'),
    {
      status: '需要你',
      time: '',
      task: '3 个任务在等你',
      host: '',
      agent: '',
      parent: '',
      parentLabel: '',
      metaLine: '',
      statusMetaLine: '需要你',
      detail: '',
    },
  )

  // Explicit new payload fields (task, host, agent, parent, detail, at) override legacy truncation
  assert.deepEqual(
    formatCardText(
      '已完成：Acme-Agent-Platform 多开…',
      '已完成\nClaude Code · prod-dev-box',
      'done',
      'zh-CN',
      'prod-dev-box',
      {
        task: 'Acme-Agent-Platform 多开发者协作与权限重构',
        agent: 'Claude Code',
        parent: '主架构评审',
        detail: '已补齐全部 18 个单测并验证深浅色模式与移动端排版无溢出。',
        at: tNow - 125_000,
        now: tNow,
      },
    ),
    {
      status: '已完成',
      time: '2 分钟前',
      task: 'Acme-Agent-Platform 多开发者协作与权限重构',
      host: 'prod-dev-box',
      agent: 'Claude Code',
      parent: '主架构评审',
      parentLabel: '父会话：主架构评审',
      metaLine: 'prod-dev-box · Claude Code · 父会话：主架构评审',
      statusMetaLine: '已完成 · prod-dev-box · Claude Code · 父会话：主架构评审',
      detail: '已补齐全部 18 个单测并验证深浅色模式与移动端排版无溢出。',
    },
  )
  assert.deepEqual(
    formatCardText(
      'Approval needed: API refactor',
      '',
      'needs',
      'en',
      'prod-dev-box',
      {
        task: 'API refactor & streaming alert card',
        agent: 'Codex',
        parent: 'Main orchestrator',
        detail: 'Codex wants to run: go test ./internal/...',
        at: tNow - 10_000,
        now: tNow,
      },
    ),
    {
      status: 'Needs you',
      time: 'just now',
      task: 'API refactor & streaming alert card',
      host: 'prod-dev-box',
      agent: 'Codex',
      parent: 'Main orchestrator',
      parentLabel: 'Parent: Main orchestrator',
      metaLine: 'prod-dev-box · Codex · Parent: Main orchestrator',
      statusMetaLine: 'Needs you · prod-dev-box · Codex · Parent: Main orchestrator',
      detail: 'Codex wants to run: go test ./internal/...',
    },
  )

  // Mobile swipe-to-dismiss gesture thresholds (horizontal or upward only)
  assert.equal(evaluateSwipeDismiss(70, 10), 'horizontal')
  assert.equal(evaluateSwipeDismiss(-70, 5), 'horizontal')
  assert.equal(evaluateSwipeDismiss(5, -45), 'up')
  assert.equal(evaluateSwipeDismiss(5, 80), null, 'downward swipe does not dismiss')
  assert.equal(evaluateSwipeDismiss(30, 5), null, 'short horizontal drag snaps back')
  assert.equal(evaluateSwipeDismiss(0, -20), null, 'short upward drag snaps back')
  assert.deepEqual(computeSwipeOffset(4, -3), { x: 0, y: 0, active: false })
  assert.deepEqual(computeSwipeOffset(28, 6), { x: 28, y: 0, active: true })
  assert.deepEqual(computeSwipeOffset(4, -22), { x: 0, y: -22, active: true })
  assert.deepEqual(computeSwipeOffset(4, 24), { x: 0, y: 0, active: false })

  // Sub-agent legacy body context extraction (both zh-CN and en)
  assert.deepEqual(
    parseAlertBodyContext('Codex 要运行命令：npm test\n由「主任务」派出 · Codex · gpu-02', 'WP2'),
    { host: 'gpu-02', agent: 'Codex', parent: '主任务', detail: 'Codex 要运行命令：npm test' },
  )
  assert.deepEqual(
    parseAlertBodyContext("Started by 'Main' · Claude Code · dev-box", 'API docs'),
    { host: 'dev-box', agent: 'Claude Code', parent: 'Main', detail: '' },
  )
  // Single-line prose with " · " (no known agent or parent) stays as detail, not misparsed as context
  assert.deepEqual(
    parseAlertBodyContext('完成 3 项改动 · 耗时 12s', 'WP2'),
    { host: '', agent: '', parent: '', detail: '完成 3 项改动 · 耗时 12s' },
  )

  // Relative time formatting (zh-CN & en) and missing/invalid timestamps
  assert.equal(formatRelativeTime(undefined, tNow, 'zh-CN'), '')
  assert.equal(formatRelativeTime(0, tNow, 'en'), '')
  assert.equal(formatRelativeTime(tNow + 5000, tNow, 'zh-CN'), '刚刚')
  assert.equal(formatRelativeTime(tNow - 45_000, tNow, 'zh-CN'), '刚刚')
  assert.equal(formatRelativeTime(tNow - 45_000, tNow, 'en'), 'just now')
  assert.equal(formatRelativeTime(tNow - 120_000, tNow, 'zh-CN'), '2 分钟前')
  assert.equal(formatRelativeTime(tNow - 120_000, tNow, 'en'), '2 min ago')
  assert.equal(formatRelativeTime(tNow - 7_200_000, tNow, 'zh-CN'), '2 小时前')
  assert.equal(formatRelativeTime(tNow - 7_200_000, tNow, 'en'), '2 h ago')
  assert.equal(formatRelativeTime(tNow - 172_800_000, tNow, 'zh-CN'), '2 天前')
  assert.equal(formatRelativeTime(tNow - 172_800_000, tNow, 'en'), '2 d ago')
  assert.equal(formatParentLabel('主会话', 'zh-CN'), '父会话：主会话')
  assert.equal(formatParentLabel('Main', 'en'), 'Parent: Main')
  assert.equal(formatParentLabel('', 'zh-CN'), '')

  // resolveAlertFields + evaluateInPageAlert carry rich fields and default `at` to arrival time
  const richPayload = {
    title: 'Done: Build',
    title_zh: '已完成：构建',
    body: 'All passed\nClaude Code · prod-1',
    body_zh: '全部通过\nClaude Code · prod-1',
    task: 'Build & Deploy Pipeline',
    task_zh: '构建与发布流水线',
    host: 'prod-1',
    agent: 'Claude Code',
    agent_zh: 'Claude Code',
    parent: 'Release Manager',
    parent_zh: '发布主会话',
    detail: 'All 42 tests passed and image built cleanly.',
    detail_zh: '全部 42 个测试通过，镜像构建完成。',
    url: '/agents?s=s1&pane=p1',
    tag: 'rich-1',
    seq: 1001,
    kind: 'done',
  }
  assert.deepEqual(resolveAlertFields(richPayload, 'zh-CN'), {
    title: '已完成：构建',
    body: '全部通过\nClaude Code · prod-1',
    task: '构建与发布流水线',
    host: 'prod-1',
    agent: 'Claude Code',
    parent: '发布主会话',
    detail: '全部 42 个测试通过，镜像构建完成。',
  })
  const evalRich = evaluateInPageAlert(richPayload, {
    lang: 'zh-CN',
    isCovered: () => false,
    dismissed: createDismissedAlertMemory(),
    seen: createDismissedAlertMemory(),
    now: tNow,
  })
  assert.equal(evalRich.action, 'show')
  assert.equal(evalRich.item.task, '构建与发布流水线')
  assert.equal(evalRich.item.host, 'prod-1')
  assert.equal(evalRich.item.agent, 'Claude Code')
  assert.equal(evalRich.item.parent, '发布主会话')
  assert.equal(evalRich.item.detail, '全部 42 个测试通过，镜像构建完成。')
  assert.equal(evalRich.item.at, tNow, 'missing payload.at falls back to arrival timestamp')

  const evalWithAt = evaluateInPageAlert({ ...richPayload, tag: 'rich-2', seq: 1002, at: tNow - 60_000 }, {
    lang: 'en',
    isCovered: () => false,
    dismissed: createDismissedAlertMemory(),
    seen: createDismissedAlertMemory(),
    now: tNow,
  })
  assert.equal(evalWithAt.item.at, tNow - 60_000)
  assert.equal(evalWithAt.item.detail, 'All 42 tests passed and image built cleanly.')
  assert.equal(evalWithAt.item.parent, 'Release Manager')

  // resolveAlertText picks zh fields for zh-CN and English fields for en
  const bilingual = {
    title: 'Done: Build API',
    title_zh: '已完成：构建接口',
    body: 'Claude Code · prod-1',
    body_zh: 'Claude Code · prod-1',
  }
  assert.deepEqual(resolveAlertText(bilingual, 'zh-CN'), {
    title: '已完成：构建接口',
    body: 'Claude Code · prod-1',
  })
  assert.deepEqual(resolveAlertText(bilingual, 'en'), {
    title: 'Done: Build API',
    body: 'Claude Code · prod-1',
  })
  // Falls back to title when title_zh is omitted (e.g. SW handoff)
  assert.deepEqual(resolveAlertText({ title: 'Done: Task A', body: 'dev-box' }, 'zh-CN'), {
    title: 'Done: Task A',
    body: 'dev-box',
  })

  // Compact single-line formatter
  assert.equal(formatPillLabel('需要批准：WP2 下载按钮', 'needs', 'zh-CN'), '需要你：WP2 下载按钮')
  assert.equal(formatPillLabel('需要回答：重构日志', 'needs', 'zh-CN'), '需要你：重构日志')
  assert.equal(formatPillLabel('出错停止：Codex 任务', 'failed', 'zh-CN'), '出错停止：Codex 任务')
  assert.equal(formatPillLabel('已完成：WP2 下载按钮', 'done', 'zh-CN'), '已完成：WP2 下载按钮')
  assert.equal(formatPillLabel('Approval needed: WP2', 'needs', 'en'), 'Needs you: WP2')
  assert.equal(formatPillLabel('Stopped with an error: Codex', 'failed', 'en'), 'Stopped with an error: Codex')
  assert.equal(formatPillLabel('Done: WP2', 'done', 'en'), 'Done: WP2')
  // Summary titles kept as-is without duplicating prefix
  assert.equal(formatPillLabel('3 个任务在等你', 'needs', 'zh-CN'), '3 个任务在等你')
  assert.equal(formatPillLabel('3 tasks waiting for you', 'needs', 'en'), '3 tasks waiting for you')

  assert.equal(
    formatPillTooltip('需要批准：WP2', '运行 npm test\ndev-box · Claude Code'),
    '需要批准：WP2\n运行 npm test\ndev-box · Claude Code',
  )
  assert.equal(formatPillTooltip('出错停止：A', ''), '出错停止：A')
}

// 3. Queue semantics: only 1 visible card, newer replaces older, +N overflow capped at 5.
{
  const {
    INPAGE_AUTO_DISMISS_MS,
    INPAGE_MAX_OVERFLOW,
    INPAGE_MAX_QUEUE,
    pushAlertQueue,
    dismissAlertQueueItem,
    dismissAlertQueueByTag,
  } = logicMod

  assert.equal(INPAGE_AUTO_DISMISS_MS, 12_000, 'done auto-dismiss timeout is 12s')
  assert.equal(INPAGE_MAX_OVERFLOW, 5, '+N dropdown lists at most 5 unseen items')
  assert.equal(INPAGE_MAX_QUEUE, 6, '1 visible card + up to 5 overflow items')

  let q = []
  for (let i = 1; i <= 8; i++) {
    q = pushAlertQueue(q, {
      id: i,
      kind: i % 2 === 0 ? 'failed' : 'needs',
      title: `需要批准：Task ${i}`,
      body: `Claude Code · host-${i}`,
      url: `/agents?s=s1&pane=p${i}`,
      tag: `tag-${i}`,
    })
  }
  assert.equal(q.length, 6, 'queue caps at 1 visible + 5 overflow')
  assert.equal(q[0].id, 8, 'newest alert replaces visible card')
  assert.deepEqual(
    q.slice(1).map((x) => x.id),
    [7, 6, 5, 4, 3],
    'up to 5 previous unseen alerts stay in +N dropdown newest-first',
  )

  // Updating an existing tag replaces in-place and promotes to visible card without duplicating.
  q = pushAlertQueue(q, {
    id: 9,
    kind: 'failed',
    title: '出错停止：Task 5',
    body: 'rate limit',
    url: '/agents?s=s1&pane=p5',
    tag: 'tag-5',
  })
  assert.equal(q.length, 6)
  assert.equal(q[0].id, 9)
  assert.equal(q.filter((x) => x.tag === 'tag-5').length, 1)

  // Dismissing current card promotes next unseen item.
  q = dismissAlertQueueItem(q, 9)
  assert.equal(q[0].id, 8)
  assert.equal(q.length, 5)

  // Dismissing by tag removes matching item cleanly.
  q = dismissAlertQueueByTag(q, 'tag-6')
  assert.equal(q.some((x) => x.tag === 'tag-6'), false)
  assert.equal(q.length, 4)
}

// 4. Auto-dismiss rules: needs/failed never auto-dismiss; done is 12s and only
//    counts down while visible+focused and not hovered/focused/menuOpen,
//    preserving remaining time across pauses.
{
  const {
    INPAGE_AUTO_DISMISS_MS,
    shouldAutoDismissKind,
    shouldPauseAutoDismiss,
    createAutoDismissTimer,
    syncAutoDismissTimer,
    remainingAutoDismissMs,
  } = logicMod

  assert.equal(shouldAutoDismissKind('needs'), false, 'needs never auto-dismisses')
  assert.equal(shouldAutoDismissKind('failed'), false, 'failed never auto-dismisses')
  assert.equal(shouldAutoDismissKind('done'), true, 'done auto-dismisses')

  assert.equal(createAutoDismissTimer(1, 'needs'), null)
  assert.equal(createAutoDismissTimer(2, 'failed'), null)

  // Pause conditions: hidden, unfocused, hovered, focused, or menuOpen
  assert.equal(
    shouldPauseAutoDismiss({ hovered: false, focused: false, menuOpen: false, pageVisible: true, pageFocused: true }),
    false,
  )
  assert.equal(
    shouldPauseAutoDismiss({ hovered: false, focused: false, menuOpen: false, pageVisible: false, pageFocused: true }),
    true,
    'hidden page pauses countdown',
  )
  assert.equal(
    shouldPauseAutoDismiss({ hovered: false, focused: false, menuOpen: false, pageVisible: true, pageFocused: false }),
    true,
    'blurred window pauses countdown',
  )
  assert.equal(shouldPauseAutoDismiss({ hovered: true, focused: false, menuOpen: false }), true)
  assert.equal(shouldPauseAutoDismiss({ hovered: false, focused: true, menuOpen: false }), true)
  assert.equal(shouldPauseAutoDismiss({ hovered: false, focused: false, menuOpen: true }), true)
  // Mouse enters + keyboard focuses + mouse leaves -> still paused because focused=true.
  assert.equal(shouldPauseAutoDismiss({ hovered: true, focused: true, menuOpen: false }), true)
  assert.equal(shouldPauseAutoDismiss({ hovered: false, focused: true, menuOpen: false }), true)
  // Default (pageVisible/pageFocused omitted) stays compatible with callers
  assert.equal(shouldPauseAutoDismiss({ hovered: false, focused: false, menuOpen: false }), false)

  // Countdown progression for 'done': does not tick while hidden/blurred, resumes remaining time
  let timer = createAutoDismissTimer(10, 'done', INPAGE_AUTO_DISMISS_MS)
  assert.equal(remainingAutoDismissMs(timer, 0), 12_000)

  // Arrives while page is hidden -> stays paused at full 12s even after 60s
  timer = syncAutoDismissTimer(timer, true, 0)
  assert.equal(remainingAutoDismissMs(timer, 60_000), 12_000)

  // User switches back (visible + focused) at t=60s -> starts ticking
  timer = syncAutoDismissTimer(timer, false, 60_000)
  assert.equal(remainingAutoDismissMs(timer, 64_000), 8_000)

  // User blurs window at t=64s -> pauses with 8s left
  timer = syncAutoDismissTimer(timer, true, 64_000)
  assert.equal(remainingAutoDismissMs(timer, 64_000), 8_000)
  // 5 minutes pass while blurred -> still 8s left
  assert.equal(remainingAutoDismissMs(timer, 364_000), 8_000)

  // User returns at t=364s -> resumes from 8s
  timer = syncAutoDismissTimer(timer, false, 364_000)
  assert.equal(remainingAutoDismissMs(timer, 367_000), 5_000)

  // User hovers card at t=367s -> pauses with 5s left
  timer = syncAutoDismissTimer(timer, true, 367_000)
  assert.equal(remainingAutoDismissMs(timer, 390_000), 5_000)

  // User unhovers at t=390s -> resumes remaining 5s -> expires at t=395s
  timer = syncAutoDismissTimer(timer, false, 390_000)
  assert.equal(remainingAutoDismissMs(timer, 395_000), 0)
}

// 5. Hover pause gating (mouse only on hover-capable devices) & title ownership.
{
  const { shouldTrackHoverPause } = logicMod

  // Real mouse pointer on hover-capable device enables hover pause.
  assert.equal(shouldTrackHoverPause('mouse', true), true)
  // Touch taps never enter hover pause (even on hybrid laptops with hover: hover).
  assert.equal(shouldTrackHoverPause('touch', true), false)
  assert.equal(shouldTrackHoverPause('touch', false), false)
  // Synthetic mouse events on non-hover touch devices do not trigger hover pause.
  assert.equal(shouldTrackHoverPause('mouse', false), false)
  assert.equal(shouldTrackHoverPause('pen', true), false)
  assert.equal(shouldTrackHoverPause(undefined, true), false)

  // Only agents.ts waitingTitle manages document.title; InPageAlerts has no title-prefix side effects.
  assert.equal(
    existsSync(fileURLToPath(new URL('../src/pageTitle.ts', import.meta.url))),
    false,
    'pageTitle.ts removed',
  )
  assert.ok(!inPageSource.includes('document.title'), 'InPageAlerts does not write document.title')
  assert.ok(!inPageSource.includes('pageTitle'), 'InPageAlerts has no stale pageTitle import')
  assert.ok(
    agentsSource.includes('document.title = formatWindowTitle(lastWaitingCount, effectiveLocationTitle())'),
    'agents.ts waitingTitle / syncDocumentTitle directly owns document.title',
  )
}

// 6. Top-right main content anchor computation across layouts (desktop, tablet, split, dock, dynamic header).
{
  const { computeTopRightAnchor } = anchorMod
  const rect = (top, left, width, height) => ({ top, left, right: left + width, bottom: top + height, width, height })

  // Standard page (1440px desktop): sidebar 224px on left, header 56px tall.
  assert.deepEqual(
    computeTopRightAnchor([rect(56, 224, 1216, 844)], 1440),
    { top: 56, right: 0, left: 224 },
  )

  // Header grows dynamically (e.g., lineage bar or banner appears, 56 -> 92).
  assert.deepEqual(
    computeTopRightAnchor([rect(92, 224, 1216, 808)], 1440),
    { top: 92, right: 0, left: 224 },
  )

  // Agents Chat side-by-side split with open right dock (360px wide): picks rightmost pane, stops before dock.
  assert.deepEqual(
    computeTopRightAnchor([rect(84, 280, 360, 790), rect(84, 641, 439, 790)], 1440),
    { top: 84, right: 360, left: 280 },
  )

  // Stacked split panes (tablet portrait 820px): picks topmost pane at top-right.
  assert.deepEqual(
    computeTopRightAnchor([rect(96, 52, 768, 500), rect(597, 52, 768, 500)], 820),
    { top: 96, right: 0, left: 52 },
  )

  // Tablet landscape (1180px) with open sidebar (260px) and tab bar + lineage bar (top=112).
  assert.deepEqual(
    computeTopRightAnchor([rect(112, 260, 920, 688)], 1180),
    { top: 112, right: 0, left: 260 },
  )

  // Phone (390px) below 44px topbar.
  assert.deepEqual(
    computeTopRightAnchor([rect(44, 0, 390, 800)], 390),
    { top: 44, right: 0, left: 0 },
  )

  // Empty/hidden rects fall back cleanly to (0, 0, 0).
  assert.deepEqual(computeTopRightAnchor([rect(0, 0, 0, 0)], 1440), {
    top: 0,
    right: 0,
    left: 0,
  })
}

// 7. UI, CSS, touch-target, reduced-motion, phone responsive, and dead-code contracts.
{
  assert.equal(
    existsSync(fileURLToPath(new URL('../src/components/composerTop.ts', import.meta.url))),
    false,
    'composerTop.ts deleted',
  )
  assert.ok(!appCssSource.includes('.inpage-alert-open'), 'Big blue Open button CSS removed')
  assert.ok(!inPageSource.includes('inpage-alert-open'), 'Big blue Open button markup removed')
  assert.ok(inPageSource.includes('evaluateInPageAlert'), 'InPageAlerts delegates to unified evaluateInPageAlert')
  assert.ok(inPageSource.includes('onPushInPageAlert'), 'InPageAlerts listens for server-side WS inpage_alert')
  assert.ok(inPageSource.includes('isAlertTargetSuppressed'), 'Parent-banner dedup with WaitingSubagentsBar preserved')
  assert.ok(inPageSource.includes('isAlertCoveredByTargets'), 'InPageAlerts evaluates full target list on summary alerts')
  assert.ok(inPageSource.includes('onPushAlertDismiss'), 'InPageAlerts listens for server-side WS alert_dismiss')
  assert.ok(
    !inPageSource.includes('inpage-card-view') &&
      !inPageSource.includes('inpage-card-more') &&
      !inPageSource.includes('inpage-card-bar') &&
      !inPageSource.includes('inpage-menu-bar') &&
      !appCssSource.includes('inpage-card-bar') &&
      inPageSource.includes('inpage-more-toggle') &&
      inPageSource.includes('inpage-card-hover-view'),
    'Card uses whole-card click with hover-only View link and in-card expandable overflow list (no colored View button or external +N pill)',
  )
  assert.ok(
    inPageSource.includes('onPointerEnter=') &&
      inPageSource.includes('shouldTrackHoverPause(e.pointerType, canDeviceHover())') &&
      inPageSource.includes('onPointerLeave={() => setHovered(false)}') &&
      inPageSource.includes('onPointerCancel={() => setHovered(false)}') &&
      inPageSource.includes('onFocus={() => setFocused(true)}') &&
      inPageSource.includes('setFocused(false)') &&
      inPageSource.includes('shouldPauseAutoDismiss') &&
      inPageSource.includes('shouldAutoDismissKind'),
    'Auto-dismiss gates hover pause to real mouse pointers and tracks focus, visibility, and kind rules',
  )
  assert.ok(inPageSource.includes('is-leaving') && inPageSource.includes('prefers-reduced-motion'), 'Exit transition respects prefers-reduced-motion')

  const inpageStart = appCssSource.indexOf('/* In-page agent alerts')
  const inpageEnd = appCssSource.indexOf('/* Host helper daemon section')
  const css = appCssSource.slice(inpageStart, inpageEnd)
  assert.ok(css.includes('width: min(400px,'), 'Desktop & tablet landscape card width is 400px (within 380-420px)')
  assert.ok(
    css.includes('background: var(--alert-surface);') &&
      css.includes('border: 1px solid var(--line-strong);') &&
      css.includes('box-shadow: var(--shadow-alert);') &&
      !css.includes('--inpage-tone') &&
      !css.includes('var(--ok)'),
    'Neutral popover surface & border with no status background/border tinting and no green done styling',
  )
  assert.ok(
    css.includes('.inpage-ic.is-needs { color: var(--warn); }') &&
      css.includes('.inpage-ic.is-failed { color: var(--danger); }') &&
      css.includes('.inpage-ic.is-done { color: var(--fg-3); }'),
    'Status expressed only via 16px icon color (amber/red/neutral gray)',
  )
  assert.ok(css.includes('-webkit-line-clamp: 2;') && css.includes('overflow-wrap: anywhere;'), 'Task and detail clamp cleanly to 2 lines without overflow')
  assert.ok(!css.includes('infinite'), 'No repeated pulsing or blinking animations')
  assert.ok(
    css.includes('@media (min-width: 600px) and (max-width: 1023.98px) and (orientation: portrait)') &&
      css.includes('width: min(380px,'),
    'Tablet portrait uses 380px top-right card (within 360-400px)',
  )
  assert.ok(
    css.includes('@media (max-width: 599.98px)') &&
      !css.includes('.inpage-alerts { display: none; }') &&
      css.includes('+ 12px'),
    'Phone portrait shows full-width top banner with 12px side margins',
  )
  assert.ok(
    css.includes('@media (max-height: 500px)') &&
      css.includes('width: min(360px,'),
    'Phone landscape shows compact top-right card (max 360px wide)',
  )
  assert.ok(
    css.includes('overflow-y: auto;') &&
      css.includes('100dvh') &&
      css.includes('env(safe-area-inset-bottom, 0px)') &&
      css.includes('min-height: 44px;') &&
      !css.includes('- 200px)'),
    'Expanded in-card list bounds height to remaining viewport with a >=1-row floor and scrollable card fallback',
  )
  assert.ok(css.includes('width: 44px;') && css.includes('height: 44px;') && css.includes('@media (pointer: coarse)'), 'Close button and coarse touch targets enforce >= 44px hit areas')
  assert.ok(css.includes('@media (prefers-reduced-motion: reduce)'), 'Reduced motion disables enter/leave animation')
}

// 10. Accessible names include alert status for both main card (incl. phone
//     portrait where visual meta is hidden) and expanded overflow list items.
{
  const {
    formatCardText,
    formatCardAccessibleLabel,
    formatOverflowAccessibleLabel,
  } = logicMod

  const tNow = 1_733_110_120_000
  for (const [kind, zhStatus, enStatus] of [
    ['needs', '需要你', 'Needs you'],
    ['failed', '出错停止', 'Stopped with an error'],
    ['done', '已完成', 'Done'],
  ]) {
    const zhCard = formatCardText('同名任务', '详细信息\nClaude Code · prod-1', kind, 'zh-CN', 'prod-1', {
      task: '同名任务',
      agent: 'Claude Code',
      detail: '详细信息',
      at: tNow - 5_000,
      now: tNow,
    })
    const zhMain = formatCardAccessibleLabel(zhCard)
    const zhRow = formatOverflowAccessibleLabel(zhCard)
    assert.ok(zhMain.includes(zhStatus) && zhMain.includes('同名任务') && zhMain.includes('详细信息'), `zh main aria-label includes status for ${kind}: ${zhMain}`)
    assert.ok(zhRow.includes(zhStatus) && zhRow.includes('同名任务') && zhRow.includes('刚刚'), `zh overflow aria-label includes status for ${kind}: ${zhRow}`)

    const enCard = formatCardText('Same Task', 'Detail line\nCodex · prod-1', kind, 'en', 'prod-1', {
      task: 'Same Task',
      agent: 'Codex',
      detail: 'Detail line',
      at: tNow - 5_000,
      now: tNow,
    })
    const enMain = formatCardAccessibleLabel(enCard)
    const enRow = formatOverflowAccessibleLabel(enCard)
    assert.ok(enMain.includes(enStatus) && enMain.includes('Same Task') && enMain.includes('Detail line'), `en main aria-label includes status for ${kind}: ${enMain}`)
    assert.ok(enRow.includes(enStatus) && enRow.includes('Same Task') && enRow.includes('just now'), `en overflow aria-label includes status for ${kind}: ${enRow}`)
  }

  // Same task name across different statuses must produce distinct accessible names.
  const rowNames = ['needs', 'failed', 'done'].map((kind) =>
    formatOverflowAccessibleLabel(
      formatCardText('同名任务', '', kind, 'zh-CN', '', { task: '同名任务', at: tNow, now: tNow }),
    ),
  )
  assert.equal(new Set(rowNames).size, 3, 'overflow accessible names distinguish needs/failed/done')

  // InPageAlerts wires aria-label on both main card button and overflow row buttons.
  assert.ok(
    inPageSource.includes('aria-label={headAriaLabel}') &&
      inPageSource.includes('aria-label={itemAriaLabel}') &&
      inPageSource.includes('formatCardAccessibleLabel(') &&
      inPageSource.includes('formatOverflowAccessibleLabel('),
    'InPageAlerts sets explicit aria-label with status on both main card and overflow rows',
  )
}

// 8. Summary alert suppression against parent WaitingSubagentsBar targets:
//    - all covered -> suppressed (do not render card)
//    - partially covered -> NOT suppressed (render summary card as usual)
//    - missing targets -> NOT suppressed
{
  const { isAlertCoveredByTargets, normalizeAlertTargets } = logicMod
  const { formatAgentTargetKey, setSuppressedAlertTargets, isAlertTargetSuppressed } = suppressMod

  const subA = '/agents?s=sess1&pane=w1%3Ap2'
  const subB = '/agents?s=sess1&pane=w1%3Ap3'
  const other = '/agents?s=sess2&pane=w1%3Ap9'

  setSuppressedAlertTargets('parent-summary-test', [
    formatAgentTargetKey('sess1', 'w1:p2'),
    formatAgentTargetKey('sess1', 'w1:p3'),
  ])

  const targetsAll = normalizeAlertTargets([subA, subB])
  assert.equal(
    isAlertCoveredByTargets('/agents?group=needs', targetsAll, isAlertTargetSuppressed),
    true,
    'summary alert whose targets are ALL suppressed by parent waiting bar is suppressed',
  )

  const targetsPartial = normalizeAlertTargets([subA, other])
  assert.equal(
    isAlertCoveredByTargets('/agents?group=needs', targetsPartial, isAlertTargetSuppressed),
    false,
    'summary alert with an uncovered target still displays',
  )

  assert.equal(
    isAlertCoveredByTargets('/agents?group=needs', normalizeAlertTargets([]), isAlertTargetSuppressed),
    false,
    'summary alert without target list is not wrongly suppressed',
  )

  setSuppressedAlertTargets('parent-summary-test', [])
  assert.equal(
    isAlertCoveredByTargets('/agents?group=needs', targetsAll, isAlertTargetSuppressed),
    false,
    'once parent waiting bar clears, summary alert is no longer suppressed',
  )
}

// 9. Page-side dismissed alert memory (tag -> seq, max 50 entries, 10m TTL):
//    when WS alert_dismiss beats an in-flight SW handoff, older/equal seq is
//    suppressed (and still ACKed to sw.js), while newer seq displays normally.
{
  const {
    createDismissedAlertMemory,
    INPAGE_DISMISS_MAX,
    INPAGE_DISMISS_TTL_MS,
  } = logicMod

  assert.equal(INPAGE_DISMISS_MAX, 50)
  assert.equal(INPAGE_DISMISS_TTL_MS, 10 * 60 * 1000)

  const mem = createDismissedAlertMemory()
  const t0 = 1_000_000

  mem.record('pane-1', 2000, t0)
  assert.equal(mem.isSuperseded('pane-1', 1500, t0 + 100), true, 'older seq is suppressed')
  assert.equal(mem.isSuperseded('pane-1', 2000, t0 + 100), true, 'equal seq is suppressed')
  assert.equal(mem.isSuperseded('pane-1', 2001, t0 + 100), false, 'newer seq displays normally')
  assert.equal(mem.isSuperseded('pane-2', 1500, t0 + 100), false, 'unrelated tag not suppressed')
  assert.equal(mem.isSuperseded('pane-1', undefined, t0 + 100), false, 'missing seq not falsely suppressed')

  // Recording an older seq never downgrades a newer recorded seq.
  mem.record('pane-1', 1000, t0 + 200)
  assert.equal(mem.isSuperseded('pane-1', 1500, t0 + 300), true)

  // TTL expiry after 10 minutes stops suppressing.
  assert.equal(mem.isSuperseded('pane-1', 1500, t0 + INPAGE_DISMISS_TTL_MS + 1), false)

  // Capacity cap: retains only the 50 most recent tags.
  mem.clear()
  for (let i = 1; i <= 55; i++) {
    mem.record(`tag-${i}`, 5000, t0 + i)
  }
  assert.equal(mem.size(), 50)
  assert.equal(mem.isSuperseded('tag-1', 4000, t0 + 100), false, 'evicted oldest tag')
  assert.equal(mem.isSuperseded('tag-6', 4000, t0 + 100), true, 'retained 50th most recent tag')
  assert.equal(mem.isSuperseded('tag-55', 4000, t0 + 100), true, 'retained newest tag')

  // Static contract: InPageAlerts tracks alert_dismiss (tag -> seq) and passes
  // dismissedRef & seenRef to evaluateInPageAlert so superseded/duplicate alerts
  // return ACK true without displaying.
  assert.ok(
    inPageSource.includes('createDismissedAlertMemory') &&
      inPageSource.includes('dismissedRef.current.record(') &&
      inPageSource.includes('dismissed: dismissedRef.current') &&
      inPageSource.includes('seen: seenRef.current'),
    'InPageAlerts tracks alert_dismiss and (tag, seq) dedup and returns ACK true when superseded',
  )
}

// Diagnostic admin alerts (screen fallbacks & answer refusals) must never render
// as "出错停止" / "Stopped with an error" and must stay visible until dismissed.
{
  const { classifyInPageAlert, formatCardText, formatStatusLabel, shouldAutoDismissKind } = logicMod
  assert.equal(
    classifyInPageAlert({ title: 'Terminal fallback (claude)', title_zh: '对话页退回终端（claude）', kind: 'diagnostic' }),
    'diagnostic',
    'diagnostic kind must classify distinctly (not needs/failed)',
  )
  assert.equal(formatStatusLabel('diagnostic', 'zh-CN'), '诊断提醒')
  assert.equal(formatStatusLabel('diagnostic', 'en'), 'Diagnostic')
  assert.equal(shouldAutoDismissKind('diagnostic'), false, 'diagnostic alerts must persist until opened or dismissed')

  const zhCard = formatCardText('对话页退回终端（claude）', '回答确认页底部出现无法识别的内容 · 累计 1 次', 'diagnostic', 'zh-CN', '', { agent: 'claude' })
  assert.equal(zhCard.status, '诊断提醒')
  assert.ok(!zhCard.statusMetaLine.includes('出错停止'), `diagnostic card must not say 出错停止: ${zhCard.statusMetaLine}`)

  const enCard = formatCardText('Answer card refused (prod-1)', '#1: prompt mismatch', 'diagnostic', 'en', 'prod-1', { agent: 'claude' })
  assert.equal(enCard.status, 'Diagnostic')
  assert.ok(!enCard.statusMetaLine.includes('Stopped with an error'), `diagnostic card must not say Stopped with an error: ${enCard.statusMetaLine}`)
}

console.log('inpage-alerts tests passed')
