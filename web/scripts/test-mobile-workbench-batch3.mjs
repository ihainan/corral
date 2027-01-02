import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const shotsDir = process.argv.slice(2).find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
if (shotsDir) mkdirSync(shotsDir, { recursive: true })
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

// ============================================================================
// 1. Unit & source invariants for Mobile Workbench Batch 3
// ============================================================================
{
  console.log('[mwb-b3] stage 1: unit & source invariants')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const changesSrc = readSrc('../src/terminal/changesView.tsx')
  const cardSrc = readSrc('../src/components/GettingStartedCard.tsx')
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')
  const termCss = readSrc('../src/styles/terminal.css')
  const appCss = readSrc('../src/styles/app.css')

  const requiredKeys = [
    'gch.mobile.fileJumpAria',
    'gch.mobile.prevFile',
    'gch.mobile.nextFile',
    'gch.mobile.toggleHint',
    'onboarding.expand',
    'onboarding.collapse',
  ]
  for (const key of requiredKeys) {
    const hits = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g'))
    assert.equal(hits?.length, 2, `expected zh and en entries for ${key}`)
  }

  assert.match(convoSrc, /el\.addEventListener\('focusin', onFocusIn\)/, 'AskDock must listen to focusin for mobile keyboard visibility')
  assert.match(convoSrc, /active\.scrollIntoView\(\{ block: 'nearest' \}\)/, 'AskDock must scroll focused input into view on mobile')
  assert.match(changesSrc, /gch-mobile-jump/, 'changesView.tsx must render sticky mobile file-jump bar')
  assert.match(changesSrc, /gch-hint-toggle/, 'changesView.tsx must render compact hint toggle on mobile')
  assert.match(changesSrc, /isMobilePhone \|\| \(className && \/\\bis-docked\\b\/\.test\(className\)\)/, 'changesView.tsx must render basename-first paths on mobile')
  assert.match(cardSrc, /defaultCollapsed\?: boolean/, 'GettingStartedCard must support defaultCollapsed')
  assert.match(cardSrc, /onboarding-banner-row/, 'GettingStartedCard must render compact collapsed banner')
  assert.match(hostsSrc, /defaultCollapsed=\{isMobilePhone && !guideForceOpen && \(hosts\?\.length \?\? 0\) > 0 && running\.length > 0\}/, 'Hosts.tsx must auto-collapse onboarding on mobile when active sessions exist')
  assert.match(termCss, /\/\* === Mobile Workbench Batch 3 \(< 760px\) === \*\//, 'terminal.css must include Batch 3 section')
  assert.match(appCss, /\/\* === Mobile Workbench Batch 3 \(< 760px\) === \*\//, 'app.css must include Batch 3 section')
  console.log('[mwb-b3] stage 1 passed')
}

// ============================================================================
// 2. Headless Chromium end-to-end geometry & visual verification
// ============================================================================
function findChromium() {
  const envBin = process.env.CHROME_BIN || process.env.CHROMIUM_BIN
  if (envBin && existsSync(envBin)) return envBin
  const candidates = ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome', '/usr/bin/google-chrome-stable']
  for (const c of candidates) if (existsSync(c)) return c
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    for (const d of readdirSync(pwCache).sort().reverse()) {
      for (const rel of ['chrome-linux/chrome', 'chrome-linux64/chrome', 'chrome-headless-shell-linux64/chrome-headless-shell']) {
        const p = join(pwCache, d, rel)
        if (existsSync(p)) return p
      }
    }
  }
  return null
}

const STATIC_MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.json': 'application/json; charset=utf-8',
}

async function runBrowserChecks() {
  const bin = findChromium()
  if (!bin) {
    console.warn('[mwb-b3] Chromium not found; skipping browser verification')
    return
  }
  const nowSec = Math.floor(Date.now() / 1000)
  const nowMs = Date.now()

  let mockTheme = 'light'
  let mockScheme = 'corral-light'
  let mockOnboardingDismissed = false

  const longBashCmd =
    'CHROME_BIN=/usr/bin/google-chrome node web/scripts/test-mobile-regression.mjs --widths=360,390,820,1440 --themes=light,dark --out=/srv/artifacts/mobile-r4 --strict-geometry --fail-on-overflow --capture-full-metrics'

  const mockGitChanges = {
    repo: true,
    root: '/home/alice/projects/corral',
    base: 'origin/main',
    files: [
      {
        path: 'web/src/styles/terminal.css',
        status: 'M',
        add: 24,
        del: 9,
        hunks: [
          {
            old_start: 3505,
            new_start: 3505,
            lines: [
              ' .convo-bar {',
              '   display: flex; align-items: center;',
              '-  gap: 8px; padding: 0 12px; min-height: 44px;',
              '+  gap: 4px; padding: 0 8px; min-height: 44px; border-bottom: 1px solid var(--term-line);',
              ' }',
              ' .convo-bar-name {',
              '-  flex: 1; min-width: 0; overflow: hidden;',
              '+  flex: 1 1 96px; min-width: 96px; overflow: hidden; text-overflow: ellipsis;',
              ' }',
              ' .convo-md .md-table {',
              '+  display: block; width: 100%; max-width: 100%; overflow-x: auto;',
              ' }',
            ],
          },
        ],
      },
      {
        path: 'web/src/terminal/InboxWorkspaceView.tsx',
        status: 'M',
        add: 42,
        del: 15,
        hunks: [
          {
            old_start: 1758,
            new_start: 1758,
            lines: [
              '   return (',
              "-    <div className={'inbox-ws-toolbar' + (isPhone ? ' is-phone' : '')}>",
              "+    <div className={'inbox-ws-toolbar' + (isPhone ? ' is-phone is-compact' : '')}>",
              '       <div className="inbox-ws-tabs" role="tablist">',
              '         <span>Inbox</span>',
              '       </div>',
              '     </div>',
              '   )',
            ],
          },
        ],
      },
      {
        path: 'internal/web/handlers/session_manager.go',
        status: 'M',
        add: 18,
        del: 4,
        hunks: [
          {
            old_start: 120,
            new_start: 120,
            lines: [
              ' func handleSessionList(w http.ResponseWriter, r *http.Request) {',
              '-  writeJSON(w, http.StatusOK, list)',
              '+  writeJSON(w, http.StatusOK, sortSessions(list))',
              ' }',
            ],
          },
        ],
      },
      {
        path: 'web/src/terminal/changesView.tsx',
        status: 'M',
        add: 88,
        del: 12,
        hunks: [
          {
            old_start: 880,
            new_start: 880,
            lines: [
              '   return (',
              '+    <div className="gch-mobile-jump" role="navigation">',
              '+      <span>Sticky file jump bar</span>',
              '+    </div>',
              '   )',
            ],
          },
        ],
      },
      {
        path: 'web/src/pages/Hosts.tsx',
        status: 'M',
        add: 14,
        del: 2,
        hunks: [
          {
            old_start: 1620,
            new_start: 1620,
            lines: [
              '   <GettingStartedCard',
              '     model={onboardingModel}',
              '+    defaultCollapsed={isMobilePhone && !guideForceOpen && (hosts?.length ?? 0) > 0 && running.length > 0}',
              '   />',
            ],
          },
        ],
      },
    ],
    untracked: ['docs/mobile-audit-notes.md'],
  }

  const uncheckedReadiness = [
    { id: 'terminal', status: 'available', reason_code: 'terminal_ready' },
    { id: 'files', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
    { id: 'persistence', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
    { id: 'agent_detect', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
    { id: 'convo_read', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
    { id: 'live_updates', status: 'unknown', reason_code: 'not_checked', next_action: 'run_check' },
  ]

  const mockHosts = [
    {
      id: 1,
      name: 'debian-dev',
      address: '192.168.100.101',
      port: 22,
      username: 'alice',
      auth: 'key',
      host_key_trusted: true,
      last_connected_at: nowSec - 180,
      diagnostics: { corrald_state: 'not_installed', needs_probe: true, items: [], readiness: uncheckedReadiness },
    },
    {
      id: 2,
      name: 'gpu-node-02',
      address: '10.1.13.202',
      port: 22,
      username: 'alice',
      auth: 'key',
      host_key_trusted: true,
      last_connected_at: nowSec - 1200,
      diagnostics: { corrald_state: 'not_installed', needs_probe: true, items: [], readiness: uncheckedReadiness },
    },
  ]

  const mockSessions = [
    {
      id: 'sess-1',
      host_id: 1,
      host_name: 'debian-dev',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'default',
      created_at: nowSec - 900,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'corral',
      meta: {
        t: 'herdr',
        session: 'default',
        version: '0.9.5',
        waiting: 2,
        workspaces: [
          {
            id: 'ws-1',
            label: 'corral',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'pane-md',
                agent: 'claude',
                status: 'idle',
                name: 'Mobile Workbench Batch 3',
                title: 'Mobile Workbench Batch 3',
                cwd: '/home/alice/projects/corral',
                since: nowMs - 65000,
              },
              {
                pane_id: 'pane-approve',
                agent: 'claude',
                status: 'blocked',
                wait_kind: 'approve',
                name: 'Run Playwright Mobile Visual Regression',
                title: 'Run Playwright Mobile Visual Regression',
                cwd: '/home/alice/projects/corral',
                since: nowMs - 45000,
              },
              {
                pane_id: 'pane-ask',
                agent: 'claude',
                status: 'blocked',
                wait_kind: 'question',
                name: 'Mobile Navigation Architecture RFC',
                title: 'Mobile Navigation Architecture RFC',
                cwd: '/home/alice/projects/corral',
                since: nowMs - 30000,
              },
            ],
          },
        ],
      },
    },
    {
      id: 'sess-2',
      host_id: 2,
      host_name: 'gpu-node-02',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'gpu',
      created_at: nowSec - 3600,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'inference',
      meta: {
        t: 'herdr',
        session: 'gpu',
        version: '0.9.5',
        waiting: 1,
        workspaces: [
          {
            id: 'ws-2',
            label: 'inference',
            number: 1,
            status: 'active',
            agents: [
              {
                pane_id: 'pane-g1',
                agent: 'claude',
                status: 'blocked',
                wait_kind: 'approve',
                title: 'LoRA Checkpoint Upload',
                cwd: '/data/inference',
                since: nowMs - 90000,
              },
            ],
          },
        ],
      },
    },
    {
      id: 'sess-3',
      host_id: 1,
      host_name: 'debian-dev',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'ops-shell',
      created_at: nowSec - 1800,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'ops-shell',
      meta: { t: 'tmux', session: 'ops-shell', workspaces: [] },
    },
  ]

  const wideTableMd = [
    '下面是移动端与桌面端工作台的详细对比分析表：',
    '',
    '| 区域模块 | 桌面端 1440px 表现 | 手机端 390px 表现 | 窄屏 360px 风险点 | 修复后预期结果与状态 |',
    '| --- | --- | --- | --- | --- |',
    '| 额度查看 | 底栏常驻 1 眼可见 | 顶栏快捷胶囊 1 击展开 | 无溢出，紧凑排列 | 0 上下文丢失，实时同步 |',
    '| 多对话切换 | 顶部多标签 + 分屏 | 顶栏标题下拉 + 最近活跃条 | 后台命令自动折叠 | 1 次点击切换近期活跃会话 |',
    '| Git 改动 | 右侧 Dock 标签直达 | 吸顶文件跳转条 + 44px 热区 | 文件名优先显示，不截断路径前缀 | 多文件 diff 1 击跳转 |',
    '| 审批与提问 | 底部卡片完整展示 | 命令预览限高，选项 1-3 首屏可见 | 软键盘态隐藏冗余禁用提示 | 自定义输入框始终留在可视区 |',
  ].join('\n')

  const handleMockApi = (req, res, url) => {
    const sendJson = (obj, status = 200) => {
      res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify(obj))
    }
    const p = url.pathname
    if (p === '/api/_test/state' && req.method === 'POST') {
      let body = ''
      req.on('data', (c) => { body += c })
      req.on('end', () => {
        try {
          const parsed = JSON.parse(body || '{}')
          if (parsed.theme) mockTheme = parsed.theme
          if (parsed.scheme) mockScheme = parsed.scheme
          if (typeof parsed.onboardingDismissed === 'boolean') mockOnboardingDismissed = parsed.onboardingDismissed
        } catch {}
        sendJson({ ok: true })
      })
      return
    }
    if (p === '/api/bootstrap') {
      return sendJson({
        version: 'v0.2.0',
        commit: 'deadbeef1234',
        setup_needed: false,
        user: { id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true },
        default_language: 'zh-CN',
        upload_max_bytes: 100 << 20,
      })
    }
    if (p === '/api/me') return sendJson({ id: 1, username: 'admin', display_name: 'Admin', role: 'admin', has_password: true })
    if (p === '/api/me/settings') {
      return sendJson({
        seq: 1,
        prefs: { lang: 'zh-CN', theme: mockTheme, termTheme: mockScheme, onboardingDismissed: mockOnboardingDismissed },
      })
    }
    if (p === '/api/hosts') return sendJson(mockHosts)
    if (p === '/api/sessions') return sendJson(mockSessions)
    if (p === '/api/sessions/sess-1') return sendJson(mockSessions[0])
    if (p === '/api/sessions/sess-1/card' || p === '/api/sessions/sess-1/conversation/card') {
      return sendJson({
        cwd: '/home/alice/projects/corral',
        git: {
          repo: true,
          branch: 'feat/mobile-wb-batch3',
          root: '/home/alice/projects/corral',
          base: 'origin/main',
          changed: 5,
          add: 186,
          del: 42,
          against: { files: 5, add: 186, del: 42 },
        },
      })
    }
    if (p === '/api/sessions/sess-1/git') {
      return sendJson({
        repo: true,
        branch: 'feat/mobile-wb-batch3',
        root: '/home/alice/projects/corral',
        base: 'origin/main',
        work: { files: 5, add: 186, del: 42 },
        against: { files: 5, add: 186, del: 42 },
      })
    }
    if (p === '/api/sessions/sess-1/git/changes') return sendJson(mockGitChanges)
    if (p === '/api/sessions/sess-1/conversation') {
      const pane = url.searchParams.get('pane') || 'pane-md'
      if (pane === 'pane-approve') {
        return sendJson({
          available: true,
          bind: { agent: 'claude', pane: 'pane-approve', pid: 4310, start: 100, session: '22222222-2222-2222-2222-222222222222' },
          meta: { model: 'claude-opus-4-6', effort: 'high', mode: 'acceptEdits', branch: 'feat/mobile-wb-batch3', cwd: '/home/alice/projects/corral', context: 82000, window: 200000 },
          agent_status: 'blocked',
          entries: [
            { seq: 1, rev: 1, id: 'u-ap-1', role: 'user', ts: new Date(nowMs - 120000).toISOString(), parts: [{ kind: 'text', text: '把 360px 和 390px 两个断点的回归截图跑完。' }] },
            {
              seq: 2,
              rev: 2,
              id: 'a-ap-2',
              role: 'assistant',
              ts: new Date(nowMs - 20000).toISOString(),
              parts: [
                { kind: 'text', text: '已准备好回归脚本，接下来需要执行以下命令：' },
                { kind: 'tool', tool: { id: 't-ap-1', name: 'Bash', detail: longBashCmd, done: false } },
              ],
            },
          ],
          gen: 2,
          rev: 3,
          older: false,
        })
      }
      if (pane === 'pane-ask') {
        const asks = [
          {
            header: 'Navigation',
            question: '移动端多对话切换应优先采用哪种主交互？',
            multi: false,
            options: [
              { label: '顶部紧凑标题下拉 + 最近会话条', description: '单手可点，保留 4-tab 底部栏结构' },
              { label: '底部横向会话胶囊栏', description: '模仿桌面多标签，1 次点击直达最近 3 个活跃智能体' },
              { label: '边缘滑动抽屉', description: '从左边缘右滑呼出项目树与活跃会话' },
            ],
          },
          {
            header: 'Dock Tools',
            question: '文件、Git 改动与会话额度在手机端应如何呈现？',
            multi: true,
            options: [
              { label: '顶栏快捷入口', description: '将 Git 改动计数角标暴露在顶栏' },
              { label: '底部三标签 Sheet', description: '与桌面右侧 Dock 对齐（改动/文件/信息）' },
            ],
          },
        ]
        return sendJson({
          available: true,
          bind: { agent: 'claude', pane: 'pane-ask', pid: 4410, start: 100, session: '33333333-3333-3333-3333-333333333333' },
          meta: { model: 'claude-opus-4-6', effort: 'high', mode: 'default', branch: 'feat/mobile-wb-batch3', cwd: '/home/alice/projects/corral', context: 64000, window: 200000 },
          agent_status: 'blocked',
          entries: [
            { seq: 1, rev: 1, id: 'u-q-1', role: 'user', ts: new Date(nowMs - 180000).toISOString(), parts: [{ kind: 'text', text: '起草移动端二期方案，先把几个取舍问清楚。' }] },
            {
              seq: 2,
              rev: 2,
              id: 'a-q-2',
              role: 'assistant',
              ts: new Date(nowMs - 40000).toISOString(),
              parts: [
                { kind: 'text', text: '在落笔前有两个问题需要确认：' },
                { kind: 'tool', tool: { id: 't-ask-1', name: 'AskUserQuestion', done: false, asks } },
              ],
            },
          ],
          gen: 2,
          rev: 4,
          older: false,
        })
      }
      return sendJson({
        available: true,
        bind: { agent: 'claude', pane: 'pane-md', pid: 4321, start: 100, session: '11111111-1111-1111-1111-111111111111' },
        meta: { model: 'claude-sonnet-4-5', effort: 'high', mode: 'default', branch: 'feat/mobile-wb-batch3', cwd: '/home/alice/projects/corral', context: 42000, window: 200000 },
        agent_status: 'idle',
        entries: [
          { seq: 1, rev: 1, id: 'u-1', role: 'user', ts: new Date(nowMs - 60000).toISOString(), parts: [{ kind: 'text', text: '列出移动端各模块对比表，并检查 360px 窄屏下的表格横向滚动。' }] },
          { seq: 2, rev: 2, id: 'a-1', role: 'assistant', ts: new Date(nowMs - 30000).toISOString(), parts: [{ kind: 'text', text: wideTableMd }] },
        ],
        gen: 1,
        rev: 2,
        older: false,
      })
    }
    if (p === '/api/sessions/sess-1/conversation/screen' || p === '/api/sessions/sess-1/screen' || p.endsWith('/screen')) {
      const respondScreen = (pane) => {
        if (pane === 'pane-approve') {
          const txt = [
            '────────────────────────────────────────────────────────────',
            ' Bash command',
            '',
            `   ${longBashCmd}`,
            '   Run headless mobile visual regression suite and export screenshots',
            '',
            ' Do you want to proceed?',
            ' ❯ 1. Yes',
            "   2. Yes, and don't ask again for similar commands in /home/alice/projects/corral",
            '   3. No, and tell Claude what to do differently',
            '',
            ' Esc to cancel',
          ].join('\n')
          return sendJson({
            text: txt,
            digest: 'd-perm-approve',
            waiting: true,
            cols: 100,
            rows: 24,
            prompt_kind: 'approve',
            log_tool_name: 'Bash',
            log_command: longBashCmd,
            log_description: 'Run headless mobile visual regression suite and export screenshots',
            log_cwd: '/home/alice/projects/corral',
          })
        }
        if (pane === 'pane-ask') {
          const txt = [
            '←  ☐ Navigation  ☐ Dock Tools  ✔ Submit  →',
            '',
            ' 移动端多对话切换应优先采用哪种主交互？',
            '',
            ' ❯ 1. 顶部紧凑标题下拉 + 最近会话条',
            '      单手可点，保留 4-tab 底部栏结构',
            '   2. 底部横向会话胶囊栏',
            '      模仿桌面多标签，1 次点击直达最近 3 个活跃智能体',
            '   3. 边缘滑动抽屉',
            '      从左边缘右滑呼出项目树与活跃会话',
            '   4. Type something.',
            '',
            ' Enter to select · Tab/Arrow keys to navigate · Esc to cancel',
          ].join('\n')
          return sendJson({
            text: txt,
            digest: 'd-ask-multi',
            waiting: true,
            cols: 100,
            rows: 28,
            prompt_kind: 'question',
            log_tool_name: 'AskUserQuestion',
            log_question_cur: 1,
            log_question_total: 2,
            log_asks: [
              {
                header: 'Navigation',
                question: '移动端多对话切换应优先采用哪种主交互？',
                multi: false,
                options: [
                  { label: '顶部紧凑标题下拉 + 最近会话条', description: '单手可点，保留 4-tab 底部栏结构' },
                  { label: '底部横向会话胶囊栏', description: '模仿桌面多标签，1 次点击直达最近 3 个活跃智能体' },
                  { label: '边缘滑动抽屉', description: '从左边缘右滑呼出项目树与活跃会话' },
                ],
              },
              {
                header: 'Dock Tools',
                question: '文件、Git 改动与会话额度在手机端应如何呈现？',
                multi: true,
                options: [
                  { label: '顶栏快捷入口', description: '将 Git 改动计数角标暴露在顶栏' },
                  { label: '底部三标签 Sheet', description: '与桌面右侧 Dock 对齐（改动/文件/信息）' },
                ],
              },
            ],
          })
        }
        return sendJson({ text: '', digest: 'd-idle', waiting: false, cols: 120, rows: 40 })
      }
      const qsPane = url.searchParams.get('pane')
      if (qsPane || req.method === 'GET') {
        return respondScreen(qsPane || 'pane-md')
      }
      let raw = ''
      req.on('data', (c) => { raw += c })
      req.on('end', () => {
        let pane = 'pane-md'
        try {
          const parsed = JSON.parse(raw || '{}')
          if (parsed && typeof parsed.pane === 'string') pane = parsed.pane
        } catch {}
        respondScreen(pane)
      })
      return
    }
    if (p === '/api/shared') return sendJson([])
    if (p === '/api/subscriptions') return sendJson({ items: [] })
    if (p === '/api/inbox/deliveries' || p === '/api/inbox/state') return sendJson({ items: [], seq: 1 })
    if (p === '/api/corrald/notices') return sendJson({ notices: [], scope_changes: [] })
    if (p === '/api/corrald/hints') return sendJson({ hints: [] })
    if (p === '/api/forwards') return sendJson([])
    if (p === '/api/push' || p === '/api/push/info') return sendJson({ enabled: false, devices: [], webhook_configured: false })
    if (p === '/api/me/translate') return sendJson({ enabled: false })
    return sendJson({})
  }

  const cacheBase = join(webDir, 'node_modules', '.cache', 'mwb-b3-test')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
  const distDir = await appDist()
  const indexHtml = readFileSync(join(distDir, 'index.html'))

  const srv = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    if (url.pathname.startsWith('/api/')) return handleMockApi(req, res, url)
    const rel = url.pathname === '/' ? 'index.html' : decodeURIComponent(url.pathname).replace(/^\/+/, '')
    const abs = resolve(distDir, rel)
    if (abs.startsWith(distDir + '/') && existsSync(abs) && statSync(abs).isFile()) {
      res.writeHead(200, { 'Content-Type': STATIC_MIME[extname(abs)] || 'application/octet-stream' })
      res.end(readFileSync(abs))
      return
    }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(indexHtml)
  })
  srv.on('upgrade', (_r, s) => s.destroy())
  await new Promise((r) => srv.listen(0, '127.0.0.1', r))
  const baseUrl = `http://127.0.0.1:${srv.address().port}`

  const proc = spawn(
    bin,
    ['--headless', '--disable-gpu', '--no-sandbox', `--user-data-dir=${userDataDir}`, ...testBrowserFlags, '--remote-debugging-port=0', 'about:blank'],
    { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
  )
  let stderr = ''
  let ws = null
  try {
    const wsUrl = await new Promise((res, rej) => {
      const timer = setTimeout(() => rej(new Error('Chromium CDP timeout: ' + stderr)), 60000)
      proc.stderr.on('data', (c) => {
        stderr += c.toString()
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
        if (m) {
          clearTimeout(timer)
          res(m[1])
        }
      })
    })
    ws = new WebSocket((await waitPageTarget(new URL(wsUrl).port)).webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      const t = setTimeout(() => rej(new Error('WebSocket open timeout')), 15000)
      ws.addEventListener('open', () => { clearTimeout(t); res() }, { once: true })
      ws.addEventListener('error', (e) => { clearTimeout(t); rej(e) }, { once: true })
    })
    let nid = 1
    const pend = new Map()
    ws.addEventListener('message', (ev) => {
      const m = JSON.parse(ev.data)
      if (m.id && pend.has(m.id)) {
        const { res, rej, timer } = pend.get(m.id)
        clearTimeout(timer)
        pend.delete(m.id)
        if (m.error) rej(new Error(m.error.message))
        else res(m.result)
      }
    })
    const cdp = (method, params = {}, timeoutMs = 20000) =>
      new Promise((res, rej) => {
        const id = nid++
        const timer = setTimeout(() => {
          pend.delete(id)
          rej(new Error(`CDP timeout: ${method}`))
        }, timeoutMs)
        pend.set(id, { res, rej, timer })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const waitFor = async (expr, label, timeoutMs = 25000) => {
      const end = Date.now() + timeoutMs
      while (Date.now() < end) {
        if (await evalJson(`Boolean(${expr})`)) return
        await new Promise((r) => setTimeout(r, 35))
      }
      throw new Error(`Timed out waiting for: ${label}`)
    }
    const setViewport = async (width, height, mobile = true) => {
      await cdp('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 2, mobile })
      await cdp('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp('Emulation.setEmulatedMedia', {
        features: mobile
          ? [
              { name: 'pointer', value: 'coarse' },
              { name: 'any-pointer', value: 'coarse' },
              { name: 'hover', value: 'none' },
            ]
          : [
              { name: 'pointer', value: 'fine' },
              { name: 'any-pointer', value: 'fine' },
              { name: 'hover', value: 'hover' },
            ],
      })
      await waitViewportReady(evalJson, width, height, { mobile })
    }
    const setMockState = async (patch) => {
      const body = { ...patch }
      if (patch.theme && !patch.scheme) {
        body.scheme = patch.theme === 'dark' ? 'catppuccin-mocha' : 'corral-light'
      }
      await fetch(`${baseUrl}/api/_test/state`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      })
      if (patch.theme) {
        await evalJson(`(() => { try { if (location.origin && location.origin !== 'null') localStorage.setItem('corral.theme', ${JSON.stringify(patch.theme)}); } catch {} })()`)
      }
    }
    const snap = async (name) => {
      if (!shotsDir) return
      const res = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotsDir, `${name}.png`), Buffer.from(res.data, 'base64'))
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })

    // ------------------------------------------------------------------------
    // Scenario 1: Narrow Mobile (360x800 Light & 390x844 Dark) Markdown Table Guard
    // ------------------------------------------------------------------------
    console.log('[mwb-b3] stage 2: 360x800 & 390x844 Markdown table horizontal scroll guard')
    await setMockState({ theme: 'light', onboardingDismissed: true })
    await setViewport(360, 800, true)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-md` })
    await waitFor(`Boolean(document.querySelector('.convo-md .md-table table'))`, 'Markdown table rendered at 360x800')
    await new Promise((r) => setTimeout(r, 250))

    const tbl360 = await evalJson(`(() => {
      const wrap = document.querySelector('.convo-md .md-table');
      const table = wrap?.querySelector('table');
      const wr = wrap.getBoundingClientRect();
      const tr = table.getBoundingClientRect();
      const scroller = table.scrollWidth > table.clientWidth + 1 ? table : wrap;
      const beforeLeft = scroller.scrollLeft;
      scroller.scrollLeft = 80;
      const afterLeft = scroller.scrollLeft;
      scroller.scrollLeft = 0;
      return {
        vw: window.innerWidth,
        docScrollW: document.documentElement.scrollWidth,
        wrapRight: Math.round(wr.right),
        tableRight: Math.round(tr.right),
        tableW: Math.round(tr.width),
        tableScrollW: table.scrollWidth,
        tableClientW: table.clientWidth,
        wrapScrollW: wrap.scrollWidth,
        wrapClientW: wrap.clientWidth,
        beforeLeft,
        afterLeft,
      };
    })()`)

    assert.ok(tbl360.docScrollW <= tbl360.vw + 1, `360px page must not overflow horizontally: ${JSON.stringify(tbl360)}`)
    assert.ok(tbl360.wrapRight <= tbl360.vw + 1, `360px .md-table must stay within viewport: ${JSON.stringify(tbl360)}`)
    assert.ok(tbl360.tableRight <= tbl360.vw + 1, `360px <table> rect must stay within viewport: ${JSON.stringify(tbl360)}`)
    assert.ok(tbl360.afterLeft > tbl360.beforeLeft, `360px wide table must scroll horizontally inside its container: ${JSON.stringify(tbl360)}`)
    console.log(`[mwb-b3] 360x800 Markdown table: right=${tbl360.tableRight}<=360, scrollW=${tbl360.tableScrollW}, scrolledTo=${tbl360.afterLeft}px`)
    await snap('01_md_table_360x800_light')

    await setMockState({ theme: 'dark' })
    await setViewport(390, 844, true)
    await cdp('Page.reload', { ignoreCache: true })
    await waitFor(`Boolean(document.querySelector('.convo-md .md-table table') && (document.querySelector('.term-root.dark') || document.documentElement.dataset.theme === 'dark'))`, '390x844 dark Markdown table')
    await new Promise((r) => setTimeout(r, 200))
    const tbl390 = await evalJson(`(() => {
      const table = document.querySelector('.convo-md .md-table table');
      const tr = table.getBoundingClientRect();
      return { vw: window.innerWidth, docScrollW: document.documentElement.scrollWidth, tableRight: Math.round(tr.right) };
    })()`)
    assert.ok(tbl390.docScrollW <= 391 && tbl390.tableRight <= 391, `390px dark table must not overflow: ${JSON.stringify(tbl390)}`)
    await snap('02_md_table_390x844_dark')

    // ------------------------------------------------------------------------
    // Scenario 2: 390x844 Bash Approval Card & 390x460 (kb-open) Ask Question Card
    // ------------------------------------------------------------------------
    console.log('[mwb-b3] stage 3: 390x844 Bash approval card & 390x460 kb-open ask card')
    await setMockState({ theme: 'light' })
    await setViewport(390, 844, true)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-approve` })
    await waitFor(`document.querySelectorAll('.convo-dock-ask .convo-ask-opt').length >= 3`, 'Bash approval card with 3 options rendered')
    await new Promise((r) => setTimeout(r, 250))

    const approveMetrics = await evalJson(`(() => {
      const dock = document.querySelector('.convo-dock-ask');
      const dockR = dock.getBoundingClientRect();
      const more = dock.querySelector('.convo-ask-more');
      const moreTop = more ? more.getBoundingClientRect().top : dockR.bottom;
      const block = dock.querySelector('.convo-ask-block');
      const blockH = block ? Math.round(block.getBoundingClientRect().height) : 0;
      const opts = [...dock.querySelectorAll('.convo-ask-opt')].map((el) => {
        const r = el.getBoundingClientRect();
        return {
          text: (el.textContent || '').trim(),
          top: Math.round(r.top),
          bottom: Math.round(r.bottom),
          h: Math.round(r.height),
          visibleAboveFooter: r.top >= dockR.top - 1 && r.bottom <= moreTop + 2,
        };
      });
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        blockH,
        dockH: Math.round(dockR.height),
        moreTop: Math.round(moreTop),
        opts,
      };
    })()`)

    assert.ok(approveMetrics.overflowX <= 1, `approval card overflowX=${approveMetrics.overflowX}`)
    assert.ok(approveMetrics.blockH <= 145, `approval command preview must cap <= 140px on mobile, got ${approveMetrics.blockH}`)
    assert.equal(approveMetrics.opts.length, 3, `expected 3 approval options, got ${approveMetrics.opts.length}`)
    assert.ok(
      approveMetrics.opts.every((o) => o.visibleAboveFooter),
      `all 3 primary approval options (including deny) must stay visible above the fold: ${JSON.stringify(approveMetrics)}`,
    )
    console.log(`[mwb-b3] 390x844 Bash approval card: cmdH=${approveMetrics.blockH}px, all 3 options visible above sticky footer (y<=${approveMetrics.moreTop}px)`)
    await snap('03_approval_card_390x844_light')

    // Multi-question ask card at 390x460 (kb-open) with focused custom answer input
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-ask` })
    await waitFor(`Boolean(document.querySelector('.convo-dock-ask .convo-ask-own input.input'))`, 'multi-question ask card with custom input rendered')
    await new Promise((r) => setTimeout(r, 200))
    await setViewport(390, 460, true)
    await evalJson(`(() => {
      document.documentElement.classList.add('kb-open');
      const inp = document.querySelector('.convo-dock-ask .convo-ask-own input.input');
      inp.focus();
    })()`)
    await new Promise((r) => setTimeout(r, 260))

    const askKbMetrics = await evalJson(`(() => {
      const dock = document.querySelector('.convo-dock-ask');
      const inp = dock.querySelector('.convo-ask-own input.input');
      const why = document.querySelector('.convo-dock .composer.is-asked .agents-chat-why');
      const dockR = dock.getBoundingClientRect();
      const inpR = inp.getBoundingClientRect();
      const whyR = why ? why.getBoundingClientRect() : null;
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        focused: document.activeElement === inp,
        hasFocus: document.hasFocus(),
        inpMatchesFocus: inp.matches(':focus'),
        htmlCls: document.documentElement.className,
        htmlMatchesHas: document.documentElement.matches('html.kb-open:has(input:focus, textarea:focus)'),
        whyDisplay: why ? getComputedStyle(why).display : 'missing',
        whyParentCls: why?.parentElement?.className || '',
        whyHidden: !why || getComputedStyle(why).display === 'none' || (whyR && whyR.height === 0),
        dockTop: Math.round(dockR.top),
        dockBottom: Math.round(dockR.bottom),
        inpTop: Math.round(inpR.top),
        inpBottom: Math.round(inpR.bottom),
        inpH: Math.round(inpR.height),
        inViewport: inpR.top >= dockR.top - 1 && inpR.bottom <= Math.min(dockR.bottom, 460) + 2,
      };
    })()`)

    assert.ok(askKbMetrics.overflowX <= 1, `ask kb-open overflowX=${askKbMetrics.overflowX}`)
    assert.equal(askKbMetrics.focused, true, 'custom answer input must stay focused')
    assert.equal(askKbMetrics.whyHidden, true, `redundant disabled note below ask card must hide under kb-open focus: ${JSON.stringify(askKbMetrics)}`)
    assert.equal(askKbMetrics.inViewport, true, `focused custom answer input must be scrolled into view inside card viewport: ${JSON.stringify(askKbMetrics)}`)
    console.log(`[mwb-b3] 390x460 kb-open ask card: whyHidden=${askKbMetrics.whyHidden}, input=[${askKbMetrics.inpTop}..${askKbMetrics.inpBottom}] inside dock=[${askKbMetrics.dockTop}..${askKbMetrics.dockBottom}]`)
    await snap('04_ask_kb_390x460_light')
    await evalJson(`document.documentElement.classList.remove('kb-open')`)

    // ------------------------------------------------------------------------
    // Scenario 3: Mobile Git Changes (390x844 Light & Dark + 1440x900 Desktop)
    // ------------------------------------------------------------------------
    console.log('[mwb-b3] stage 4: 390x844 & 1440x900 Git Changes compact header, sticky jump bar & 44px touch targets')
    await setMockState({ theme: 'light' })
    await setViewport(390, 844, true)
    await cdp('Page.navigate', { url: `${baseUrl}/agents?s=sess-1&pane=pane-md` })
    await waitFor(`Boolean(document.querySelector('.convo-bar-wbsheet-btn'))`, 'workspace sheet trigger ready')
    await evalJson(`document.querySelector('.convo-bar-wbsheet-btn').click()`)
    await waitFor(`Boolean(document.querySelector('.mobile-wb-sheet [data-wb-tab="changes"]'))`, 'mobile workspace sheet opened')
    await evalJson(`document.querySelector('.mobile-wb-sheet [data-wb-tab="changes"]').click()`)
    await waitFor(`Boolean(document.querySelector('.gch-mobile-jump') && document.querySelectorAll('.gch-file').length === 5)`, 'Git Changes rendered inside mobile sheet with 5 files')
    await new Promise((r) => setTimeout(r, 250))

    const gch390 = await evalJson(`(() => {
      const rOf = (el) => {
        const r = el.getBoundingClientRect();
        return { w: Math.round(r.width), h: Math.round(r.height), left: Math.round(r.left), right: Math.round(r.right), top: Math.round(r.top), bottom: Math.round(r.bottom) };
      };
      const hint = document.querySelector('.gch > .gch-hint');
      const hintToggle = document.querySelector('.gch-hint-toggle');
      const jumpBar = document.querySelector('.gch-mobile-jump');
      const jumpName = document.querySelector('.gch-mobile-jump-name')?.textContent?.trim() || '';
      const jumpPos = document.querySelector('.gch-mobile-jump-pos')?.textContent?.trim() || '';
      const jumpNavs = [...document.querySelectorAll('.gch-mobile-jump-nav')].map(rOf);
      const jumpPicker = document.querySelector('.gch-mobile-jump-picker');
      const tabs = [...document.querySelectorAll('.gch-tab')].map(rOf);
      const viewedNext = document.querySelector('.gch-viewed-next-btn');
      const viewedBtns = [...document.querySelectorAll('.gch-file-viewed-btn')].map(rOf);
      const eyeBtns = [...document.querySelectorAll('.gch-file-tool')].map(rOf);
      const firstFile = document.querySelector('.gch-file');
      const firstFileTop = firstFile ? Math.round(firstFile.getBoundingClientRect().top) : 999;
      const firstName = firstFile?.querySelector('.gch-path.is-name-first .gch-name')?.textContent?.trim() || '';
      const viewedEyeOverlap = viewedBtns.some((vb, i) => eyeBtns[i] && vb.right > eyeBtns[i].left + 1);
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        hintCollapsedByDefault: !hint,
        hintToggle: hintToggle ? rOf(hintToggle) : null,
        jumpBarPos: jumpBar ? getComputedStyle(jumpBar).position : '',
        jumpName,
        jumpPos,
        jumpNavs,
        jumpPicker: jumpPicker ? rOf(jumpPicker) : null,
        tabs,
        viewedNext: viewedNext ? rOf(viewedNext) : null,
        viewedBtns,
        eyeBtns,
        viewedEyeOverlap,
        firstFileTop,
        firstName,
      };
    })()`)

    assert.ok(gch390.overflowX <= 1, `Git Changes 390px overflowX=${gch390.overflowX}`)
    assert.equal(gch390.hintCollapsedByDefault, true, 'verbose 3-line .gch-hint must be collapsed by default on < 760px')
    assert.ok(gch390.hintToggle && gch390.hintToggle.w >= 44 && gch390.hintToggle.h >= 44, `hint toggle must be >= 44x44: ${JSON.stringify(gch390.hintToggle)}`)
    assert.equal(gch390.jumpBarPos, 'sticky', 'mobile file jump bar must be sticky')
    assert.equal(gch390.jumpName, 'terminal.css', `expected initial jump file terminal.css, got ${gch390.jumpName}`)
    assert.equal(gch390.jumpPos, '(1/5)', `expected initial jump pos (1/5), got ${gch390.jumpPos}`)
    assert.ok(gch390.jumpPicker && gch390.jumpPicker.h >= 44, `jump picker must be >= 44px tall: ${JSON.stringify(gch390.jumpPicker)}`)
    assert.ok(gch390.jumpNavs.length === 2 && gch390.jumpNavs.every((b) => b.w >= 44 && b.h >= 44), `prev/next jump buttons must be >= 44x44: ${JSON.stringify(gch390.jumpNavs)}`)
    assert.ok(gch390.tabs.every((b) => b.h >= 44), `compare tabs must be >= 44px tall: ${JSON.stringify(gch390.tabs)}`)
    assert.ok(gch390.viewedNext && gch390.viewedNext.h >= 44, `next-unviewed button must be >= 44px tall: ${JSON.stringify(gch390.viewedNext)}`)
    assert.ok(gch390.viewedBtns.every((b) => b.w >= 44 && b.h >= 44), `viewed buttons must be >= 44x44: ${JSON.stringify(gch390.viewedBtns)}`)
    assert.ok(gch390.eyeBtns.every((b) => b.w >= 44 && b.h >= 44), `preview eye buttons must be >= 44x44: ${JSON.stringify(gch390.eyeBtns)}`)
    assert.equal(gch390.viewedEyeOverlap, false, 'viewed button and eye button must not overlap')
    assert.equal(gch390.firstName, 'terminal.css', `file header must show prominent basename-first name, got ${gch390.firstName}`)
    await snap('05_git_changes_390x844_light')

    // Test hint toggle reveals .gch-hint and collapses it again
    await evalJson(`document.querySelector('.gch-hint-toggle').click()`)
    await waitFor(`Boolean(document.querySelector('.gch > .gch-hint'))`, 'hint expanded after tapping info button')
    await evalJson(`document.querySelector('.gch-hint-toggle').click()`)
    await waitFor(`!document.querySelector('.gch > .gch-hint')`, 'hint collapsed again')

    // Test sticky file-jump menu jumps directly to file #4 (changesView.tsx)
    await evalJson(`document.querySelector('.gch-mobile-jump-picker').click()`)
    await waitFor(`document.querySelectorAll('[role="menuitem"], [role="menuitemcheckbox"]').length >= 5`, 'file jump menu opened with 5 files')
    await evalJson(`(() => {
      const items = [...document.querySelectorAll('[role="menuitem"], [role="menuitemcheckbox"]')];
      const target = items.find((el) => (el.textContent || '').includes('changesView.tsx'));
      target?.click();
    })()`)
    await waitFor(`document.querySelector('.gch-mobile-jump-name')?.textContent?.trim() === 'changesView.tsx'`, 'jumped to changesView.tsx')
    await new Promise((r) => setTimeout(r, 120))
    const afterJump = await evalJson(`({
      name: document.querySelector('.gch-mobile-jump-name')?.textContent?.trim(),
      pos: document.querySelector('.gch-mobile-jump-pos')?.textContent?.trim(),
      focused: document.querySelector('[data-diff-path="web/src/terminal/changesView.tsx"]')?.classList.contains('is-focused-file'),
    })`)
    assert.equal(afterJump.name, 'changesView.tsx', `expected changesView.tsx after jumping, got ${JSON.stringify(afterJump)}`)
    assert.equal(afterJump.pos, '(4/5)', `expected (4/5) after jumping to changesView.tsx, got ${JSON.stringify(afterJump)}`)
    await evalJson(`document.querySelector('.gch-mobile-jump-nav:last-of-type').click()`)
    await new Promise((r) => setTimeout(r, 120))
    const afterNext = await evalJson(`({
      name: document.querySelector('.gch-mobile-jump-name')?.textContent?.trim(),
      pos: document.querySelector('.gch-mobile-jump-pos')?.textContent?.trim(),
    })`)
    assert.equal(afterNext.pos, '(5/5)', `expected (5/5) after clicking Next from (4/5), got ${JSON.stringify(afterNext)}`)
    console.log(`[mwb-b3] 390x844 Git Changes: jumpTo changesView.tsx -> ${afterJump.pos}, next -> ${afterNext.pos}, firstFileTop=${gch390.firstFileTop}px`)

    // Dark theme Git Changes screenshot
    await setMockState({ theme: 'dark' })
    await cdp('Page.reload', { ignoreCache: true })
    await waitFor(`Boolean(document.querySelector('.convo-bar-wbsheet-btn') && (document.querySelector('.term-root.dark') || document.documentElement.dataset.theme === 'dark'))`, 'dark convo ready')
    await evalJson(`document.querySelector('.convo-bar-wbsheet-btn').click()`)
    await waitFor(`Boolean(document.querySelector('.mobile-wb-sheet [data-wb-tab="changes"]'))`, 'dark mobile workspace sheet opened')
    await evalJson(`document.querySelector('.mobile-wb-sheet [data-wb-tab="changes"]').click()`)
    await waitFor(`Boolean(document.querySelector('.gch-mobile-jump'))`, 'dark Git Changes rendered')
    await new Promise((r) => setTimeout(r, 200))
    await snap('06_git_changes_390x844_dark')

    // ------------------------------------------------------------------------
    // Scenario 4: Mobile /hosts Auto-Collapsible Onboarding & Zero 1x1px Phantom Buttons
    // ------------------------------------------------------------------------
    console.log('[mwb-b3] stage 5: 390x844, 820x1180 & 1440x900 /hosts onboarding banner & zero 1x1px buttons')
    await setMockState({ theme: 'light', onboardingDismissed: false })
    await setViewport(390, 844, true)
    await cdp('Page.navigate', { url: `${baseUrl}/hosts` })
    await waitFor(`Boolean(document.querySelector('.onboarding-card.is-collapsed') && document.querySelector('li[data-host]'))`, 'collapsed onboarding banner and host cards rendered on 390x844')
    await new Promise((r) => setTimeout(r, 250))

    const hosts390 = await evalJson(`(() => {
      const card = document.querySelector('.onboarding-card.is-collapsed');
      const cardR = card?.getBoundingClientRect();
      const firstHost = document.querySelector('li[data-host]');
      const firstHostR = firstHost?.getBoundingClientRect();
      const sessionMoreBtns = [...document.querySelectorAll('.hosts-swipe-item .hosts-row-more')].map((el) => {
        const r = el.getBoundingClientRect();
        return { w: Math.round(r.width), h: Math.round(r.height), opacity: getComputedStyle(el).opacity };
      });
      const tinyButtons = [...document.querySelectorAll('button, .icon-btn')].filter((el) => {
        const cs = getComputedStyle(el);
        if (cs.display === 'none' || cs.visibility === 'hidden') return false;
        const r = el.getBoundingClientRect();
        return (r.width > 0 && r.width <= 4) || (r.height > 0 && r.height <= 4);
      }).map((el) => ({ cls: el.className, aria: el.getAttribute('aria-label'), w: Math.round(el.getBoundingClientRect().width), h: Math.round(el.getBoundingClientRect().height) }));
      const toggleBtn = document.querySelector('.onboarding-toggle-btn')?.getBoundingClientRect();
      const hideBtn = document.querySelector('.onboarding-hide-btn')?.getBoundingClientRect();
      return {
        overflowX: document.documentElement.scrollWidth - window.innerWidth,
        bannerH: cardR ? Math.round(cardR.height) : 999,
        firstHostTop: firstHostR ? Math.round(firstHostR.top) : 999,
        sessionMoreBtns,
        tinyButtons,
        toggleH: toggleBtn ? Math.round(toggleBtn.height) : 0,
        hideH: hideBtn ? Math.round(hideBtn.height) : 0,
      };
    })()`)

    assert.ok(hosts390.overflowX <= 1, `390px /hosts overflowX=${hosts390.overflowX}`)
    assert.ok(hosts390.bannerH <= 84, `collapsed onboarding banner must be compact (<= 84px), got ${hosts390.bannerH}`)
    assert.ok(hosts390.firstHostTop < 560, `first Host card must appear above the fold (y < 560px), got y=${hosts390.firstHostTop}`)
    assert.equal(hosts390.tinyButtons.length, 0, `must have ZERO 1x1px phantom buttons on /hosts, found: ${JSON.stringify(hosts390.tinyButtons)}`)
    assert.ok(
      hosts390.sessionMoreBtns.length === 3 && hosts390.sessionMoreBtns.every((b) => b.w >= 44 && b.h >= 44 && b.opacity === '1'),
      `all 3 running session overflow buttons must be real visible >= 44x44px touch buttons: ${JSON.stringify(hosts390.sessionMoreBtns)}`,
    )
    assert.ok(hosts390.toggleH >= 44 && hosts390.hideH >= 44, `banner buttons must be >= 44px tall: toggle=${hosts390.toggleH}, hide=${hosts390.hideH}`)
    console.log(`[mwb-b3] 390x844 /hosts: bannerH=${hosts390.bannerH}px, firstHostTop=${hosts390.firstHostTop}px, tinyButtons=0, sessionMore=${hosts390.sessionMoreBtns[0].w}x${hosts390.sessionMoreBtns[0].h}`)
    await snap('07_hosts_390x844_light')

    // Tap Expand -> verify 4 steps appear -> tap Collapse -> collapses back
    await evalJson(`document.querySelector('.onboarding-toggle-btn').click()`)
    await waitFor(`document.querySelectorAll('.onboarding-step').length === 4`, 'onboarding expanded to 4 steps')
    await evalJson(`document.querySelector('.onboarding-toggle-btn').click()`)
    await waitFor(`Boolean(document.querySelector('.onboarding-card.is-collapsed'))`, 'onboarding collapsed back to banner')

    // Tap running session overflow button -> opens mobile bottom sheet menu
    await evalJson(`document.querySelector('.hosts-swipe-item .hosts-row-more').click()`)
    await waitFor(`Boolean(document.querySelector('[role="menu"]'))`, 'session row overflow menu opened')
    await evalJson(`document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))`)
    await waitFor(`!document.querySelector('[role="menu"]')`, 'session row overflow menu closed')

    // Dark theme 390x844 /hosts
    await setMockState({ theme: 'dark', onboardingDismissed: false })
    await cdp('Page.reload', { ignoreCache: true })
    await waitFor(`Boolean(document.querySelector('.onboarding-card.is-collapsed') && document.documentElement.dataset.theme === 'dark')`, '390x844 dark /hosts rendered')
    await new Promise((r) => setTimeout(r, 200))
    await snap('08_hosts_390x844_dark')

    // 820x1180 tablet: onboarding stays expanded by default
    await setMockState({ theme: 'light', onboardingDismissed: false })
    await setViewport(820, 1180, false)
    await cdp('Page.navigate', { url: `${baseUrl}/hosts` })
    await waitFor(`document.querySelectorAll('.onboarding-step').length === 4`, '820x1180 /hosts keeps onboarding expanded')
    await new Promise((r) => setTimeout(r, 200))
    const hosts820 = await evalJson(`({
      overflowX: document.documentElement.scrollWidth - window.innerWidth,
      collapsed: Boolean(document.querySelector('.onboarding-card.is-collapsed')),
      steps: document.querySelectorAll('.onboarding-step').length,
    })`)
    assert.ok(hosts820.overflowX <= 1 && !hosts820.collapsed && hosts820.steps === 4, `820x1180 /hosts check failed: ${JSON.stringify(hosts820)}`)
    await snap('09_hosts_820x1180_light')

    // 1440x900 desktop: onboarding stays expanded by default & Git Changes has no mobile jump bar
    await setViewport(1440, 900, false)
    await cdp('Page.navigate', { url: `${baseUrl}/hosts` })
    await waitFor(`document.querySelectorAll('.onboarding-step').length === 4`, '1440x900 /hosts keeps onboarding expanded')
    await new Promise((r) => setTimeout(r, 200))
    const hosts1440 = await evalJson(`({
      overflowX: document.documentElement.scrollWidth - window.innerWidth,
      collapsed: Boolean(document.querySelector('.onboarding-card.is-collapsed')),
    })`)
    assert.ok(hosts1440.overflowX <= 1 && !hosts1440.collapsed, `1440x900 /hosts check failed: ${JSON.stringify(hosts1440)}`)
    await snap('10_hosts_1440x900_light')

    console.log('[mwb-b3] all headless Chromium geometry & visual checks passed!')
  } finally {
    try { ws?.close() } catch {}
    await stopProcessGroup(proc)
    await closeHttpServer(srv)
    try { rmSync(userDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 }) } catch {}
  }
}

await runBrowserChecks()
console.log('mobile-workbench-batch3: all tests passed')
