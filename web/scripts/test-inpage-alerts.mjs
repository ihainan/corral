import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript'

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
const titleMod = await loadTS('../src/pageTitle.ts')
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
    formatStatusLabel,
    formatCardText,
    formatPillLabel,
    formatPillTooltip,
    resolveAlertText,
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
    extractAlertHost('Claude Code 要运行命令：go test ./...\nClaude Code · prod-gpu-01 · ZGCAI-Blog', '修复登录跳转'),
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

  // Two-line card formatting (zh-CN & en)
  assert.deepEqual(
    formatCardText('需要批准：WP2 下载按钮', '运行 npm test\nClaude Code · gpu-01 · corral', 'needs', 'zh-CN'),
    { status: '需要你', task: 'WP2 下载按钮', host: 'gpu-01' },
  )
  assert.deepEqual(
    formatCardText('Done: ZGCAI-Common-AI-Skills 公共服务化', 'Claude Code · node-03', 'done', 'zh-CN'),
    { status: '已完成', task: 'ZGCAI-Common-AI-Skills 公共服务化', host: 'node-03' },
  )
  assert.deepEqual(
    formatCardText('Done: ZGCAI-Common-AI-Skills 公共服务化', 'Claude Code · node-03', 'done', 'en'),
    { status: 'Done', task: 'ZGCAI-Common-AI-Skills 公共服务化', host: 'node-03' },
  )
  assert.deepEqual(
    formatCardText('Stopped with an error: Build pipeline', 'rate limit', 'failed', 'en', 'ci-runner-1'),
    { status: 'Stopped with an error', task: 'Build pipeline', host: 'ci-runner-1' },
  )
  assert.deepEqual(
    formatCardText('3 个任务在等你', '', 'needs', 'zh-CN'),
    { status: '需要你', task: '3 个任务在等你', host: '' },
  )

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
    INPAGE_TITLE_SEEN_MS,
    INPAGE_MAX_OVERFLOW,
    INPAGE_MAX_QUEUE,
    pushAlertQueue,
    dismissAlertQueueItem,
    dismissAlertQueueByTag,
  } = logicMod

  assert.equal(INPAGE_AUTO_DISMISS_MS, 12_000, 'done auto-dismiss timeout is 12s')
  assert.equal(INPAGE_TITLE_SEEN_MS, 2_000, 'title prefix clears 2s after returning to visible+focused')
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
      unseen: true,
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
    unseen: true,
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

// 5. Background document.title prefix & restoration + unified pageTitle coordinator.
{
  const {
    countUnseenUrgentAlerts,
    formatBackgroundTitlePrefix,
    markAlertsSeen,
    evaluateInPageAlert,
    createDismissedAlertMemory,
  } = logicMod
  const {
    composePageTitle,
    setBasePageTitle,
    setWaitingPageTitle,
    setAlertTitlePrefix,
    getComposedPageTitle,
  } = titleMod

  const mkItem = (id, kind, unseen = true) => ({
    id,
    kind,
    title: `${kind}: Task ${id}`,
    body: '',
    url: `/agents?s=s1&pane=p${id}`,
    tag: `t-${id}`,
    unseen,
  })

  // evaluateInPageAlert marks needs/failed as unseen and done as not unseen
  const dismissed = createDismissedAlertMemory()
  const seen = createDismissedAlertMemory()
  const dNeeds = evaluateInPageAlert(
    { title: 'Approval needed: A', kind: 'needs', tag: 'k1', seq: 1 },
    { lang: 'en', isPhone: false, isCovered: () => false, dismissed, seen },
  )
  const dFailed = evaluateInPageAlert(
    { title: 'Stopped with an error: B', kind: 'failed', tag: 'k2', seq: 1 },
    { lang: 'en', isPhone: false, isCovered: () => false, dismissed, seen },
  )
  const dDone = evaluateInPageAlert(
    { title: 'Done: C', kind: 'done', tag: 'k3', seq: 1 },
    { lang: 'en', isPhone: false, isCovered: () => false, dismissed, seen },
  )
  assert.equal(dNeeds.item?.unseen, true)
  assert.equal(dFailed.item?.unseen, true)
  assert.equal(dDone.item?.unseen, false)

  // Prefix inactive -> empty
  assert.equal(formatBackgroundTitlePrefix([mkItem(1, 'needs')], 'zh-CN', false), '')
  // Only done -> empty even when active
  assert.equal(formatBackgroundTitlePrefix([mkItem(1, 'done', true)], 'zh-CN', true), '')
  // Unseen needs (zh-CN / en)
  assert.equal(formatBackgroundTitlePrefix([mkItem(1, 'needs')], 'zh-CN', true), '(1) 需要你 · ')
  assert.equal(formatBackgroundTitlePrefix([mkItem(1, 'needs')], 'en', true), '(1) Needs you · ')
  // Mixed needs + failed -> uses Needs you / 需要你 with total urgent count (ignoring done)
  const mixed = [mkItem(1, 'needs'), mkItem(2, 'failed'), mkItem(3, 'done', true)]
  assert.deepEqual(countUnseenUrgentAlerts(mixed), { total: 2, needs: 1, failed: 1 })
  assert.equal(formatBackgroundTitlePrefix(mixed, 'zh-CN', true), '(2) 需要你 · ')
  assert.equal(formatBackgroundTitlePrefix(mixed, 'en', true), '(2) Needs you · ')
  // Failed only -> uses Error / 出错
  const failedOnly = [mkItem(1, 'failed'), mkItem(2, 'failed'), mkItem(3, 'done', false)]
  assert.equal(formatBackgroundTitlePrefix(failedOnly, 'zh-CN', true), '(2) 出错 · ')
  assert.equal(formatBackgroundTitlePrefix(failedOnly, 'en', true), '(2) Error · ')

  // Marking alerts seen clears the prefix
  const seenList = markAlertsSeen(mixed)
  assert.equal(formatBackgroundTitlePrefix(seenList, 'zh-CN', true), '')
  assert.equal(markAlertsSeen(seenList), seenList, 'no-op markAlertsSeen keeps same array ref')

  // Unified pageTitle coordinator avoids conflicts with waitingTitle()
  assert.equal(composePageTitle({ baseTitle: 'Corral', waitingCount: 0, alertPrefix: '' }), 'Corral')
  assert.equal(composePageTitle({ baseTitle: 'Corral', waitingCount: 2, alertPrefix: '' }), '(2) Corral')
  assert.equal(
    composePageTitle({ baseTitle: 'Corral', waitingCount: 2, alertPrefix: '(1) 需要你 · ' }),
    '(1) 需要你 · Corral',
  )

  setBasePageTitle('Corral')
  setWaitingPageTitle(2)
  assert.equal(getComposedPageTitle(), '(2) Corral')
  setAlertTitlePrefix('(1) 需要你 · ')
  assert.equal(getComposedPageTitle(), '(1) 需要你 · Corral')
  // waitingTitle updates in background while alert prefix is active -> prefix stays intact
  setWaitingPageTitle(3)
  assert.equal(getComposedPageTitle(), '(1) 需要你 · Corral')
  // Alert prefix clears (2s visible+focus or click/close) -> restores latest waiting count
  setAlertTitlePrefix('')
  assert.equal(getComposedPageTitle(), '(3) Corral')
  setWaitingPageTitle(null)
  assert.equal(getComposedPageTitle(), 'Corral')

  // agents.ts routes waitingTitle through setWaitingPageTitle instead of writing document.title directly
  assert.ok(agentsSource.includes('setWaitingPageTitle(n)'), 'agents.ts uses unified setWaitingPageTitle')
  assert.ok(!agentsSource.includes('document.title ='), 'agents.ts does not clobber document.title directly')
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
  assert.ok(inPageSource.includes('setAlertTitlePrefix'), 'InPageAlerts coordinates document.title via pageTitle.ts')
  assert.ok(
    inPageSource.includes("t('push.inpageView')") &&
      inPageSource.includes('inpage-card-bar') &&
      inPageSource.includes('inpage-menu-bar'),
    'Card renders status bars and View action label',
  )
  assert.ok(
    inPageSource.includes('onMouseEnter={() => setHovered(true)}') &&
      inPageSource.includes('onMouseLeave={() => setHovered(false)}') &&
      inPageSource.includes('onFocus={() => setFocused(true)}') &&
      inPageSource.includes('setFocused(false)') &&
      inPageSource.includes('shouldPauseAutoDismiss') &&
      inPageSource.includes('shouldAutoDismissKind'),
    'Auto-dismiss tracks hover, focus, visibility, and kind rules',
  )
  assert.ok(inPageSource.includes('is-leaving') && inPageSource.includes('prefers-reduced-motion'), 'Exit transition respects prefers-reduced-motion')

  const inpageStart = appCssSource.indexOf('/* In-page agent alerts')
  const inpageEnd = appCssSource.indexOf('/* Host helper daemon section')
  const css = appCssSource.slice(inpageStart, inpageEnd)
  assert.ok(css.includes('width: min(364px,'), 'Desktop card width is 364px (within 340-380px)')
  assert.ok(css.includes('width: 3px;') && css.includes('--inpage-tone: var(--warn);') && css.includes('--inpage-tone: var(--danger);') && css.includes('--inpage-tone: var(--ok);'), '3px vertical status bars use warn/danger/ok tokens')
  assert.ok(css.includes('box-shadow: var(--shadow-pop);'), 'Card uses elevated shadow token')
  assert.ok(!css.includes('infinite'), 'No repeated pulsing or blinking animations')
  assert.ok(
    css.includes('@media (max-width: 759.98px)') &&
      !css.includes('.inpage-alerts { display: none; }') &&
      css.includes('+ 16px'),
    'Narrow/phone viewports show full-width card with 16px side margins',
  )
  assert.ok(css.includes('@media (pointer: coarse)') && css.includes('44px'), 'Coarse pointer enforces >= 44px touch targets')
  assert.ok(css.includes('@media (prefers-reduced-motion: reduce)'), 'Reduced motion disables slide/fade animation')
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

console.log('inpage-alerts tests passed')
