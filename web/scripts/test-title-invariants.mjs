import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// Minimal browser globals for Node tests
if (typeof globalThis.navigator === 'undefined') {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true })
}
const storeMap = new Map()
if (typeof globalThis.localStorage === 'undefined') {
  globalThis.localStorage = {
    getItem: (k) => (storeMap.has(k) ? storeMap.get(k) : null),
    setItem: (k, v) => storeMap.set(k, String(v)),
    removeItem: (k) => storeMap.delete(k),
    clear: () => storeMap.clear(),
  }
}

const i18nUrl = toDataUrl(transpile(readSrc('../src/i18n.ts')))
const i18nMod = await import(i18nUrl)
const tZh = (k, p) => {
  i18nMod.setLang('zh-CN')
  return i18nMod.t(k, p)
}
const tEn = (k, p) => {
  i18nMod.setLang('en')
  return i18nMod.t(k, p)
}

const sanitizerUrl = toDataUrl(transpile(readSrc('../src/terminal/displaySanitizer.ts')))
const sanitizer = await import(sanitizerUrl)

const treeUrl = toDataUrl(
  transpile(readSrc('../src/terminal/hostTreePolicy.ts')).replace(
    /from\s+['"]\.\/displaySanitizer['"]/g,
    `from '${sanitizerUrl}'`,
  ),
)
const tree = await import(treeUrl)

const inboxUrl = toDataUrl(
  transpile(readSrc('../src/terminal/inboxPolicy.ts')).replace(
    /from\s+['"]\.\/displaySanitizer['"]/g,
    `from '${sanitizerUrl}'`,
  ),
)
const inbox = await import(inboxUrl)

const reviveUrl = toDataUrl(transpile(readSrc('../src/terminal/reviveExited.ts')))
const revive = await import(reviveUrl)

const tabPolicyUrl = toDataUrl(transpile(readSrc('../src/terminal/agentTabPolicy.ts')))
const tabPolicy = await import(tabPolicyUrl)

const screenDecorUrl = toDataUrl(transpile(readSrc('../src/terminal/screenDecor.ts')))
const wrapWidthUrl = toDataUrl(transpile(readSrc('../src/terminal/wrapWidth.ts')))
const askScreenUrl = toDataUrl(
  transpile(readSrc('../src/terminal/askScreen.ts'))
    .replace(/from\s+['"]\.\/screenDecor['"]/, `from '${screenDecorUrl}'`)
    .replace(/from\s+['"]\.\/wrapWidth['"]/, `from '${wrapWidthUrl}'`),
)
const menuUrl = toDataUrl(
  transpile(readSrc('../src/terminal/menu.ts')).replace(
    /from\s+['"]\.\/screenDecor['"]/,
    `from '${screenDecorUrl}'`,
  ),
)
const tmuxRowUrl = toDataUrl(
  transpile(readSrc('../src/terminal/tmuxRow.ts'))
    .replace(/from\s+['"]\.\/askScreen['"]/, `from '${askScreenUrl}'`)
    .replace(/from\s+['"]\.\/menu['"]/, `from '${menuUrl}'`),
)
const tmuxRow = await import(tmuxRowUrl)

const sessionNameUrl = toDataUrl(
  transpile(readSrc('../src/terminal/sessionName.ts')).replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nUrl}'`),
)
const sessionName = await import(sessionNameUrl)
const sideStateUrl = toDataUrl(transpile(readSrc('../src/terminal/sideState.ts')))
const agentsUrl = toDataUrl(
  transpile(
    readSrc('../src/terminal/agents.ts')
      .replace("import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]')
      .replace(
        "import { api, authGen, onAuthChange, type HerdrAgent, type HerdrSummary, type Host, type SessionInfo, type TmuxSummary } from '../api'",
        'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}',
      )
      .replace(
        /import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/,
        'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, nextPollDelay: (ms) => ms, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false',
      )
      .replace("import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs')
      .replace(
        "import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'",
        'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}',
      )
      .replace(
        /import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/,
        'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false',
      ),
  )
    .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
    .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
    .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`),
)
const agents = await import(agentsUrl)

const NOW = 1_750_000_000_000

// ============================================================================
// 1. Display Sanitizer: XML, upload paths, handoff templates, brands, code fences
// ============================================================================
{
  // XML envelope extraction & metadata stripping
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('<USER_REQUEST>修复 OAuth 回调重定向</USER_REQUEST><ADDITIONAL_METADATA>host=dev</ADDITIONAL_METADATA>'),
    '修复 OAuth 回调重定向',
  )
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('<system-reminder>internal</system-reminder><local-command-caveat>x</local-command-caveat>排查 K8s 探针超时'),
    '排查 K8s 探针超时',
  )
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('<CONTEXT_SUMMARY>long summary...'),
    '',
  )

  // Image upload paths & placeholders stripped while keeping actual user prompt
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('/home/dev/.cache/corral/uploads/20261229-a.png [Image #1] 这个背景色我觉得有点丑'),
    '这个背景色我觉得有点丑',
  )
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('file:///home/dev/.cache/corral/uploads/snap.webp [Attachment: screen.png] 修复工具栏对齐'),
    '修复工具栏对齐',
  )
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('/home/dev/Downloads/error.png [Pasted text #2]'),
    '',
  )

  // Handoff templates unwrapped to inner task; bare handoff becomes empty
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('请接手 claude:858958eb（完善门户模型白名单需求）'),
    '完善门户模型白名单需求',
  )
  assert.equal(
    sanitizer.sanitizeDisplaySnippet('请接手 codex:abc123 (Fix sidebar width)'),
    'Fix sidebar width',
  )
  assert.equal(sanitizer.sanitizeDisplaySnippet('请接手 claude:858958eb'), '')

  // Terminal brand prefixes kept only when followed by a real topic; bare brands/greetings rejected
  assert.equal(sanitizer.sanitizeDisplaySnippet('Antigravity CLI · Fix OAuth'), 'Fix OAuth')
  assert.equal(sanitizer.sanitizeDisplaySnippet('Antigravity · 模型路由重构'), '模型路由重构')
  assert.equal(sanitizer.sanitizeDisplaySnippet('OC | Refactor auth middleware'), 'Refactor auth middleware')
  assert.equal(sanitizer.sanitizeDisplaySnippet('✳ Claude Code'), '')
  assert.equal(sanitizer.sanitizeDisplaySnippet('Claude Code'), '')
  assert.equal(sanitizer.sanitizeDisplaySnippet('Antigravity'), '')
  assert.equal(sanitizer.sanitizeDisplaySnippet('Antigravity CLI'), '')
  assert.equal(sanitizer.sanitizeDisplaySnippet('Codex'), '')
  assert.equal(sanitizer.sanitizeDisplaySnippet('OpenCode'), '')
  assert.equal(sanitizer.sanitizeDisplaySnippet('Greeting'), '')
  assert.equal(sanitizer.sanitizeDisplaySnippet('OC | Greeting'), '')

  // Code fence header lines skipped
  assert.equal(sanitizer.sanitizeDisplaySnippet('```ts\nconst answer = 42\n```'), 'const answer = 42')
  assert.equal(sanitizer.sanitizeDisplaySnippet('```ts'), '')
}

// ============================================================================
// 2. Terse follow-up detector & technical short-name preservation
// ============================================================================
{
  const terseCases = [
    '做吧',
    '全部做吧',
    '可以，做吧',
    '修改吧',
    '继续',
    '继续你的工作',
    '提交',
    'commit + push',
    '部署',
    '部署到生产环境',
    '删除',
    '汇报进度',
    '汇报一下当前的进度',
    '好的，你来整理和设计方案',
    '你被 kill 了',
    'yes',
    'ok',
    'go ahead',
    'ship it',
    'lgtm',
    '/compact',
    'A',
    'B',
    '1',
    '2',
    '选 A',
    '方案 A',
    'https://example.com/a/b',
    '/home/dev/repo/file.ts',
  ]
  for (const sample of terseCases) {
    assert.equal(sanitizer.isTerseFollowUpText(sample), true, `expected terse follow-up: "${sample}"`)
  }

  const validNames = [
    'UI',
    'PR',
    'Go',
    'DB',
    'V2',
    'P0',
    'KVM',
    'Corral Dev',
    'Model Hub',
    '这个背景色我觉得有点丑',
    '完善门户模型白名单需求',
    'Fix OAuth',
  ]
  for (const sample of validNames) {
    assert.equal(sanitizer.isTerseFollowUpText(sample), false, `must NOT flag valid name/task: "${sample}"`)
  }
}

// ============================================================================
// 3. agents.ts paneName, persistAgentTitle & tmuxRow explicit window precedence
// ============================================================================
{
  assert.equal(agents.paneName({ pane_id: 'p1', agent: 'claude', status: 'idle', title: '✳ Claude Code', cwd: '/repo/a' }), '')
  assert.equal(agents.paneName({ pane_id: 'p2', agent: 'agy', status: 'idle', title: 'Antigravity CLI', cwd: '/repo/a' }), '')
  assert.equal(agents.paneName({ pane_id: 'p3', agent: 'agy', status: 'working', title: 'Antigravity CLI · Fix OAuth', cwd: '/repo/a' }), 'Fix OAuth')
  assert.equal(agents.paneName({ pane_id: 'p4', agent: 'opencode', status: 'idle', title: 'OC | Greeting', cwd: '/repo/a' }), '')
  assert.equal(agents.paneName({ pane_id: 'p5', agent: 'opencode', status: 'working', title: 'OC | Add metrics', cwd: '/repo/a' }), 'Add metrics')
  assert.equal(agents.paneName({ pane_id: 'p6', agent: 'claude', status: 'working', title: 'aswap run claude', cwd: '/repo/a' }), '')
  assert.equal(agents.paneName({ pane_id: 'p7', agent: 'codex', status: 'working', title: 'codex resume 858958eb-1234-5678-9abc-def012345678', cwd: '/repo/a' }), '')

  // persistAgentTitle rejects bare brands, fallbacks, and terse follow-ups
  agents.resetPersistedAgentTitles()
  storeMap.clear()
  agents.persistAgentTitle('sess-bad-1', 'Claude Code')
  agents.persistAgentTitle('sess-bad-2', 'AI · Antigravity')
  agents.persistAgentTitle('sess-bad-3', '做吧')
  agents.persistAgentTitle('sess-bad-4', 'OC | Greeting')
  agents.persistAgentTitle('sess-bad-5', 'commit + push')
  assert.equal(agents.readPersistedAgentTitle('sess-bad-1'), undefined)
  assert.equal(agents.readPersistedAgentTitle('sess-bad-2'), undefined)
  assert.equal(agents.readPersistedAgentTitle('sess-bad-3'), undefined)
  assert.equal(agents.readPersistedAgentTitle('sess-bad-4'), undefined)
  assert.equal(agents.readPersistedAgentTitle('sess-bad-5'), undefined)

  agents.persistAgentTitle('sess-good-1', 'Antigravity CLI · 修复登录跳转')
  assert.equal(agents.readPersistedAgentTitle('sess-good-1'), '修复登录跳转')

  // Explicit user-named tmux window preferred over fallback when sessionTitle is empty
  assert.deepEqual(
    tmuxRow.tmuxRowTitleWithSource({
      sessionTitle: '',
      windowName: 'deploy-hotfix',
      autoRename: false,
      currentCmd: 'claude',
      cwd: '/repo/api',
      agent: 'claude',
    }),
    { title: 'deploy-hotfix', titleSource: 'tmux_window' },
  )
  assert.deepEqual(
    tmuxRow.tmuxRowTitleWithSource({
      sessionTitle: '',
      windowName: 'sleep',
      autoRename: true,
      currentCmd: 'sleep',
      cwd: '/repo/api',
      agent: 'claude',
    }),
    { title: 'api · Claude Code', titleSource: 'fallback' },
  )
}

// ============================================================================
// 4. Real-host golden cases in HostProjectTree
// ============================================================================
{
  const mkItem = (key, overrides = {}) => ({
    key,
    hostId: 1,
    hostName: 'debian-dev',
    cwd: '/home/dev/Projects/AI',
    title: 'AI · Antigravity',
    titleSource: 'fallback',
    where: '',
    program: 'agy',
    status: 'working',
    createdAt: NOW - 60_000,
    since: NOW - 5_000,
    ...overrides,
  })

  const items = [
    // Golden 1: Corral Dev active workspace + exited Corral Dev + terse "做吧"
    mkItem('corral-live', {
      cwd: '/home/dev/Projects/AI/Corral-wb',
      title: 'Corral Dev',
      titleSource: 'workspace',
      where: '做吧',
      program: 'claude',
      createdAt: 1000,
    }),
    mkItem('corral-exited', {
      cwd: '/home/dev/Projects/AI/Corral-wb',
      title: 'Corral Dev',
      titleSource: 'workspace',
      where: '全部做吧',
      program: 'claude',
      status: 'idle',
      exited: true,
      createdAt: 900,
    }),
    // Golden 2: 3x ZGCAI-Model-Hub observed bare fallback rows
    mkItem('mh-1', {
      cwd: '/home/dev/Projects/AI/ZGCAI-Model-Hub',
      title: 'ZGCAI-Model-Hub · Antigravity',
      titleSource: 'fallback',
      where: '请接手 claude:858958eb（完善门户模型白名单需求）',
      program: 'agy',
      createdAt: 2000,
    }),
    mkItem('mh-2', {
      cwd: '/home/dev/Projects/AI/ZGCAI-Model-Hub',
      title: 'ZGCAI-Model-Hub · Antigravity',
      titleSource: 'fallback',
      where: '/home/dev/.cache/corral/uploads/pic.png 这个背景色我觉得有点丑',
      program: 'agy',
      createdAt: 2100,
    }),
    mkItem('mh-3', {
      cwd: '/home/dev/Projects/AI/ZGCAI-Model-Hub',
      title: 'ZGCAI-Model-Hub · Antigravity',
      titleSource: 'fallback',
      where: '',
      program: 'agy',
      status: 'idle',
      createdAt: 2200,
    }),
    // Golden 3: 📁 AI bare AGY row (brand-new idle) -> concise "Antigravity", original in tooltip
    mkItem('ai-bare', {
      cwd: '/home/dev/Projects/AI',
      title: 'AI · Antigravity',
      titleSource: 'fallback',
      where: '',
      program: 'agy',
      status: 'idle',
      createdAt: 3000,
    }),
    // Golden 4: 2-char technical names ("UI", "PR", "Go", "V2") survive extractCleanTaskFromWhere
    mkItem('short-tech', {
      cwd: '/home/dev/Projects/AI/Corral-wb',
      title: 'Corral Dev',
      titleSource: 'workspace',
      where: 'UI · PR · Go · V2',
      program: 'claude',
      createdAt: 3500,
    }),
    // Golden 5: Unix-seconds timestamp for long-idle folding
    mkItem('sec-idle', {
      cwd: '/home/dev/Projects/AI',
      title: 'Old Cleanup',
      titleSource: 'session',
      status: 'idle',
      since: Math.floor((NOW - 2 * 3600_000) / 1000),
      createdAt: 3600,
    }),
  ]

  const built = tree.buildHostProjectTree(items, { filter: 'all', nowMs: NOW, totalHosts: 1 })
  const byKey = new Map(built.nodes.filter((n) => n.kind === 'session').map((n) => [n.key, n]))

  assert.equal(byKey.get('corral-live')?.displayTitle, 'Corral Dev')
  assert.equal(byKey.get('corral-live')?.inlineDetail, '')

  assert.equal(byKey.get('mh-1')?.displayTitle, '完善门户模型白名单需求')
  assert.equal(byKey.get('mh-1')?.tooltipText.includes('ZGCAI-Model-Hub · Antigravity'), true)
  assert.equal(byKey.get('mh-2')?.displayTitle, '这个背景色我觉得有点丑')
  assert.equal(byKey.get('mh-3')?.displayTitle, 'Antigravity')
  assert.equal(byKey.get('mh-3')?.tooltipText.includes('ZGCAI-Model-Hub · Antigravity'), true)

  assert.equal(byKey.get('ai-bare')?.displayTitle, 'Antigravity')
  assert.equal(byKey.get('ai-bare')?.tooltipText.includes('AI · Antigravity'), true)

  assert.equal(byKey.get('short-tech')?.displayTitle, 'Corral Dev')
  assert.equal(byKey.get('short-tech')?.inlineDetail, 'UI · PR · Go · V2')

  // Unix seconds old idle row folds into idle_group!
  assert.equal(byKey.has('sec-idle'), false, 'unix-seconds idle row >30m must fold into idle_group')
  const aiIdleGroup = built.nodes.find((n) => n.kind === 'idle_group' && n.dirPath === '/home/dev/Projects/AI')
  assert.ok(aiIdleGroup && aiIdleGroup.count === 1)
}

// ============================================================================
// 5. Cross-Surface Identity Invariant (Tree == Tab == Convo Header == Inbox == unifiedAgentTitle)
// ============================================================================
{
  const herdrSess = { id: 's1', host_id: 1, host_name: 'dev', persistence: 'herdr', mux_session: 'default' }
  const parentRow = {
    key: sessionName.agentKey(herdrSess, 'w1:p1'),
    s: herdrSess,
    a: { pane_id: 'w1:p1', agent: 'claude', status: 'working', title: '✳ Claude Code', cwd: '/home/dev/Corral-wb', session: 's-parent' },
    ws: 'Corral Dev',
    wsId: 'ws-corral',
    status: 'working',
  }
  const childRow = {
    key: sessionName.agentKey(herdrSess, 'w1:p2'),
    s: herdrSess,
    a: {
      pane_id: 'w1:p2',
      parent_pane: 'w1:p1',
      agent: 'agy',
      status: 'working',
      title: 'Antigravity CLI · Frontend Implementer',
      name: 'antigravity',
      cwd: '/home/dev/Corral-wb',
      session: 's-child',
    },
    ws: 'Corral Dev',
    wsId: 'ws-corral',
    status: 'working',
  }
  const tmuxExplicitRow = {
    key: '1|tmux|main|%3',
    s: { id: 's2', host_id: 1, host_name: 'dev', persistence: 'tmux', mux_session: 'main' },
    a: { pane_id: '%3', agent: 'codex', status: 'blocked', title: '✳ Codex', current_cmd: 'codex', cwd: '/home/dev/api', session: 's-tmux' },
    ws: 'deploy-hotfix',
    wsId: '@3',
    wsAutoRename: false,
    status: 'blocked',
  }

  const allRows = [parentRow, childRow, tmuxExplicitRow]
  assert.equal(agents.hasSameWsParent(childRow, allRows), true)
  assert.equal(agents.hasSameWsParent(parentRow, allRows), false)

  const cases = [
    { row: parentRow, titleSource: 'workspace', expected: 'Corral Dev' },
    { row: childRow, titleSource: 'session', expected: 'Frontend Implementer' },
    { row: tmuxExplicitRow, titleSource: 'tmux_window', expected: 'deploy-hotfix' },
  ]

  for (const c of cases) {
    const sameWsParent = agents.hasSameWsParent(c.row, allRows)
    const unified = agents.unifiedAgentTitle(c.row, { sameWsParent })
    const tabTitle =
      c.row.s.persistence === 'tmux'
        ? tmuxRow.tmuxRowTitle({
            sessionTitle: agents.paneName(c.row.a),
            windowName: c.row.ws,
            autoRename: c.row.wsAutoRename,
            currentCmd: c.row.a.current_cmd,
            cwd: c.row.a.cwd,
            agent: c.row.a.agent,
          })
        : tmuxRow.herdrRowTitle({
            ws: c.row.ws,
            label: c.row.a.label,
            agentName: c.row.a.name,
            agent: c.row.a.agent,
            said: agents.paneName(c.row.a) || tmuxRow.fallbackAgentTitle(c.row.a.cwd, c.row.a.agent),
            named: !!agents.paneName(c.row.a),
            sameWsParent,
          })

    const treeBuilt = tree.buildHostProjectTree(
      [
        {
          key: c.row.key,
          hostId: c.row.s.host_id,
          hostName: c.row.s.host_name,
          cwd: c.row.a.cwd,
          title: unified,
          titleSource: c.titleSource,
          where: '做吧',
          program: c.row.a.agent,
          status: c.row.status,
          since: NOW - 1000,
          createdAt: NOW - 10000,
        },
      ],
      { filter: 'all', nowMs: NOW, totalHosts: 1 },
    )
    const treeTitle = treeBuilt.nodes.find((n) => n.kind === 'session')?.displayTitle

    const header = tabPolicy.resolvePaneHeader({
      selfRow: { key: c.row.key, title: unified, where: '', program: c.row.a.agent },
      selfKey: c.row.key,
    })

    const inboxProj = inbox.buildInboxProjection(
      [
        {
          key: c.row.key,
          hostId: c.row.s.host_id,
          hostName: c.row.s.host_name,
          server: 'herdr:default',
          pane: c.row.a.pane_id,
          sessionId: c.row.s.id,
          cwd: c.row.a.cwd,
          title: unified,
          where: '',
          program: c.row.a.agent,
          status: 'blocked',
          since: NOW - 1000,
        },
      ],
      undefined,
      NOW,
    )
    const inboxTitle = inboxProj.asks[0]?.title

    assert.equal(unified, c.expected)
    assert.equal(treeTitle, unified, `HostProjectTree must match unifiedAgentTitle for ${c.row.key}`)
    assert.equal(tabTitle, unified, `AgentTabs must match unifiedAgentTitle for ${c.row.key}`)
    assert.equal(header.title, unified, `Conversation header must match unifiedAgentTitle for ${c.row.key}`)
    assert.equal(inboxTitle, unified, `FocusInboxView must match unifiedAgentTitle for ${c.row.key}`)
  }
}

// ============================================================================
// 6. Focus Inbox raw enum code localization (never leak abnormal_exit / rate_limit)
// ============================================================================
{
  assert.equal(inbox.formatInboxAskSummary('abnormal_exit', tZh), '异常退出')
  assert.equal(inbox.formatInboxAskSummary('abnormal_exit', tEn), 'Exited unexpectedly')
  assert.equal(inbox.formatInboxAskSummary('exit_unknown', tZh), '异常退出（退出原因未知）')
  assert.equal(inbox.formatInboxAskSummary('exit_unknown', tEn), 'Exited abnormally (exit reason unknown)')
  assert.equal(inbox.formatInboxAskSummary('rate_limit', tZh), '出错停下：用量到了上限')
  assert.equal(inbox.formatInboxAskSummary('rate_limit', tEn), 'Stopped on an error: usage limit reached')
  assert.equal(
    inbox.formatInboxAskSummary('<USER_REQUEST>Allow rm -rf build?</USER_REQUEST>', tEn),
    'Allow rm -rf build?',
  )
}

// ============================================================================
// 7. Desktop Menu Craft CSS & Right-Click Context Menu Wiring
// ============================================================================
{
  const appCss = readSrc('../src/styles/app.css')
  const treeSrc = readSrc('../src/terminal/HostProjectTree.tsx')
  const inboxSrc = readSrc('../src/terminal/FocusInboxView.tsx')
  const tabsSrc = readSrc('../src/pages/agentTabs.tsx')
  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  const paletteSrc = readSrc('../src/palette.tsx')
  const paletteLogicSrc = readSrc('../src/paletteLogic.ts')

  assert.match(appCss, /@media\s*\(pointer:\s*fine\)\s*\{[\s\S]*?\.menu\s+\.menu-item\s*\{[^}]*min-height:\s*28px/)
  assert.match(appCss, /@media\s*\(pointer:\s*fine\)\s*\{[\s\S]*?\.menu\s+\.menu-keys\s+kbd\s*\{[^}]*border:\s*0;[^}]*background:\s*transparent/)
  assert.match(treeSrc, /onContextMenu=/)
  assert.match(inboxSrc, /onContextMenu=/)
  assert.match(tabsSrc, /onContextMenu=/)
  assert.match(tabsSrc, /extraMenuItems\?:/)
  assert.match(agentsChatSrc, /\/agents\/restart/)
  assert.match(paletteSrc, /'c restart-agent'/)
  assert.match(paletteLogicSrc, /'restart-agent'/)
}

// ============================================================================
// 8. resolveLiveRestartPlan eligibility across all 5 kinds + empty-session disablement
// ============================================================================
{
  for (const [raw, expected] of [
    ['agy', 'agy'],
    ['Antigravity', 'agy'],
    ['claude', 'claude'],
    ['codex', 'codex'],
    ['opencode', 'opencode'],
    ['devin', 'devin'],
  ]) {
    assert.deepEqual(
      revive.resolveLiveRestartPlan({
        persistence: 'herdr',
        pane: 'w1:p1',
        rawAgent: raw,
        rowSession: 'sess-123',
        noSessionSentinel: '__no_session__',
      }),
      { visible: true, enabled: true, kind: expected, pane: 'w1:p1', session: 'sess-123' },
    )
  }

  // tmux supported too
  assert.deepEqual(
    revive.resolveLiveRestartPlan({
      persistence: 'tmux',
      pane: '%4',
      rawAgent: 'claude',
      boundSession: 'claude-sess-9',
      noSessionSentinel: '__no_session__',
    }),
    { visible: true, enabled: true, kind: 'claude', pane: '%4', session: 'claude-sess-9' },
  )

  // Empty session ID -> visible but disabled with concise 1-line hint
  assert.deepEqual(
    revive.resolveLiveRestartPlan({
      persistence: 'herdr',
      pane: 'w1:p2',
      rawAgent: 'agy',
      rowSession: '__no_session__',
      noSessionSentinel: '__no_session__',
    }),
    { visible: true, enabled: false, kind: 'agy', pane: 'w1:p2', disabledReasonKey: 'agent.restartNoSessionHint' },
  )

  // Non-resumable, exited, lost, reconnecting, or plain terminal -> hidden
  for (const hiddenCase of [
    { persistence: 'herdr', pane: 'w1:p1', rawAgent: 'pi', rowSession: 's1' },
    { persistence: 'herdr', pane: 'w1:p1', rawAgent: 'terminal', rowSession: 's1' },
    { persistence: 'herdr', pane: 'w1:p1', rawAgent: 'claude', rowSession: 's1', exited: true },
    { persistence: 'herdr', pane: 'w1:p1', rawAgent: 'claude', rowSession: 's1', standaloneExited: true },
    { persistence: 'herdr', pane: 'w1:p1', rawAgent: 'claude', rowSession: 's1', lost: true },
    { persistence: 'herdr', pane: 'w1:p1', rawAgent: 'claude', rowSession: 's1', reconnecting: true },
    { persistence: 'none', pane: 'w1:p1', rawAgent: 'claude', rowSession: 's1' },
  ]) {
    assert.deepEqual(revive.resolveLiveRestartPlan(hiddenCase), { visible: false })
  }

  // Unified restart i18n labels
  assert.equal(tZh('agent.restartItem'), '重启智能体…')
  assert.equal(tEn('agent.restartItem'), 'Restart agent…')
  assert.equal(tZh('palette.restartAgent'), '重启当前智能体')
  assert.equal(tEn('palette.restartAgent'), 'Restart current agent')
}

console.log('title-invariants: all 20+ golden cases, cross-surface identity, menu craft & restart plan tests passed')
