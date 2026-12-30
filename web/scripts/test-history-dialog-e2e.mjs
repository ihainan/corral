// Real headless Chromium E2E test + geometry/contrast/screenshot matrix for
// the History (历史对话) tab of NewAgentDialog.
//
// Pass `--require-browser` to fail instead of skipping when Chromium/Node 22+ is missing.
// Pass `--shots-dir=<dir>` to write 390 / 820 / 1440 x zh-CN / en x light / dark screenshots.
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { closeHttpServer, killProcessGroupSync, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const cliArgs = process.argv.slice(2)
const shotsDirArg = cliArgs.find((a) => a.startsWith('--shots-dir='))?.slice('--shots-dir='.length) ?? ''
const requireBrowser = cliArgs.includes('--require-browser')

function removeTempDir(dir) {
  if (!dir) return
  try {
    rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 })
  } catch (err) {
    console.warn(`warning: could not remove temp dir ${dir}: ${err.code || err.message}`)
  }
}

function findChromium() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch {
      // ignore unreadable cache
    }
  }
  return candidates.find((p) => existsSync(p))
}

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.json': 'application/json; charset=utf-8',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.png': 'image/png',
}

function sendJson(res, data, status = 200) {
  res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8' })
  res.end(JSON.stringify(data))
}

function readBody(req) {
  return new Promise((resolveBody) => {
    let raw = ''
    req.on('data', (c) => (raw += c))
    req.on('end', () => resolveBody(raw))
  })
}

function createMockServer() {
  const nowMs = Date.now()
  const nowSec = Math.floor(nowMs / 1000)

  let lang = 'zh-CN'
  let theme = 'light'
  let warningsMode = 'none' // 'none' | 'missing_tools'
  let delayNextListMs = 0
  let delayNextBodyMs = 0
  let failNextList = false
  let failNextBody = false
  let holdAuto = false
  let holdMore = false
  let holdBody = false
  let holdPreviewId = ''
  let tailOnlyToolsId = ''
  let bodyWarnEmpty = false
  const heldResolvers = { auto: [], more: [], body: [], preview: [] }

  const requests = []

  const REPO_MAIN = '/home/dev/projects/corral-monorepo-workspace'
  const WT_DIR = '/home/dev/projects/corral-wt/wt-historical-conversations-redesign'
  const API_DIR = '/home/dev/projects/corral-api-gateway'
  const DELETED_DIR = '/home/dev/projects/archived-legacy-migration-2025'
  const OPENCODE_DIR = '/home/dev/projects/opencode-shared-sandbox'

  const PAGE1 = [
    {
      id: 'claude-live-001',
      kind: 'claude',
      dir: WT_DIR,
      repo: REPO_MAIN,
      worktree: 'wt-historical-conversations-redesign',
      modified: nowMs - 8 * 60_000,
      title: '历史对话：双栏预览与正文检索改造（长标题测试不要被挤成竖列或者溢出边界）',
      first: '先排查为什么 1743 份 Claude 对话里人工对话几乎都被 sdk-cli 挤掉了',
      last: '把正文检索的取消机制接到 stdin EOF watchdog，确保远端进程立即退出',
    },
    {
      id: 'codex-hist-002',
      kind: 'codex',
      dir: REPO_MAIN,
      repo: REPO_MAIN,
      modified: nowMs - 45 * 60_000,
      title: '排查 state_5.sqlite 线程表列名兼容问题与 PRAGMA 探测',
      first: 'Codex 新老版本 state_5.sqlite 字段不同，先用 PRAGMA table_info 检查',
      last: '已补齐 source/thread_source 判断，把 exec 和 guardian_review 归为自动脚本对话',
    },
    {
      id: 'opencode-ambig-003',
      kind: 'opencode',
      dir: OPENCODE_DIR,
      repo: OPENCODE_DIR,
      modified: nowMs - 3 * 3600_000,
      title: 'OpenCode 同目录多会话恢复边界确认',
      first: '检查同一目录同时运行多个 OpenCode 时的匹配策略',
      last: '无法唯一确认时不自动跳窗格，只在行内提示可能运行中',
    },
    {
      id: 'devin-deleted-004',
      kind: 'devin',
      dir: DELETED_DIR,
      repo: DELETED_DIR,
      modified: nowMs - 26 * 3600_000,
      title: '旧版网关缓存淘汰策略复盘（原目录已删除）',
      first: '分析网关内存缓存的容量上限和按用户隔离要求',
      last: '整理完文档后删除临时实验目录',
    },
    {
      id: 'agy-hist-005',
      kind: 'agy',
      dir: API_DIR,
      repo: API_DIR,
      modified: nowMs - 5 * 86400_000,
      title: 'Antigravity 增量事件流与字节预过滤性能基准',
      first: '验证 13 GB 语料下的冷启动首屏 P95 和正文首批耗时',
      last: 'P95 1.22s，正文首批 0.39s，符合目标',
    },
  ]

  const PAGE2 = [
    {
      id: 'claude-older-006',
      kind: 'claude',
      dir: API_DIR,
      repo: API_DIR,
      modified: nowMs - 14 * 86400_000,
      title: '更早一页：SSH 多路复用通道限流排查',
      first: '复现高并发远程执行时 sshx 通道打满的问题',
      last: '增加退避重试和通道上限保护',
    },
  ]

  const AUTO_ITEMS = [
    {
      id: 'claude-sdk-auto-901',
      kind: 'claude',
      dir: REPO_MAIN,
      repo: REPO_MAIN,
      modified: nowMs - 12 * 60_000,
      title: 'nightly ci triage sdk-cli run #4021',
      first: 'Summarize failing nightly CI logs and open follow-up issue',
      auto: true,
    },
    {
      id: 'codex-exec-auto-902',
      kind: 'codex',
      dir: API_DIR,
      repo: API_DIR,
      modified: nowMs - 90 * 60_000,
      title: 'guardian_review automated diff check',
      first: 'Review PR #814 for SQL injection regressions',
      auto: true,
    },
  ]

  const AUTO_ITEMS_SESS2 = [
    {
      id: 'claude-sess2-auto-999',
      kind: 'claude',
      dir: API_DIR,
      repo: API_DIR,
      modified: nowMs - 15 * 60_000,
      title: 'ops session auto script #999',
      first: 'Run ops backup check',
      auto: true,
    },
  ]

  const BODY_HITS_BATCH1 = [
    {
      id: 'codex-hist-002',
      kind: 'codex',
      dir: REPO_MAIN,
      repo: REPO_MAIN,
      modified: nowMs - 45 * 60_000,
      title: '排查 state_5.sqlite 线程表列名兼容问题与 PRAGMA 探测',
      snippet: '这是一段很长很长的前置背景说明用于验证在窄屏下命中词也不会被挤到右侧省略号外面 PRAGMA table_info(threads) 必须完整可见',
      hit_role: 'assistant',
      hit_loc: 'row:18',
    },
    {
      id: 'agy-hist-005',
      kind: 'agy',
      dir: API_DIR,
      repo: API_DIR,
      modified: nowMs - 5 * 86400_000,
      title: 'Antigravity 增量事件流与字节预过滤性能基准',
      snippet: '前面有很多字符用于模拟正文里较靠后出现的命中位置遇到中文关键词时先做 UTF-8 与 \\uXXXX 转义字节匹配跳过不含 PRAGMA 或目标词的 256 KiB 数据块',
      hit_role: 'user',
      hit_loc: 'line:42',
    },
  ]

  const PROJECTS = [
    { path: REPO_MAIN, name: 'corral-monorepo-workspace', last_modified: nowMs - 8 * 60_000 },
    { path: OPENCODE_DIR, name: 'opencode-shared-sandbox', last_modified: nowMs - 3 * 3600_000 },
    { path: DELETED_DIR, name: 'archived-legacy-migration-2025', last_modified: nowMs - 26 * 3600_000 },
    { path: API_DIR, name: 'corral-api-gateway', last_modified: nowMs - 5 * 86400_000 },
  ]

  const ALL_BY_ID = new Map([...PAGE1, ...PAGE2, ...AUTO_ITEMS].map((x) => [`${x.kind}:${x.id}`, x]))

  let seq = 1

  const hosts = [
    {
      id: 1,
      name: 'dev-box-alpha',
      addr: '10.0.0.10',
      port: 22,
      username: 'sam',
      auth_type: 'key',
      recent_dirs: [WT_DIR, REPO_MAIN],
      capabilities: {
        checked_at: nowSec - 10,
        herdr: 'ok',
        tmux: 'ok',
        agents: {
          claude: 'ok',
          codex: 'ok',
          devin: 'ok',
          opencode: 'ok',
          agy: 'ok',
        },
      },
    },
  ]

  const sessions = [
    {
      id: 'sess-h1-main',
      host_id: 1,
      host_name: 'dev-box-alpha',
      state: 'running',
      persistence: 'herdr',
      mux_session: 'main',
      display_name: 'main',
      created_at: nowSec - 600,
      viewers: 1,
      cols: 120,
      rows: 40,
      title: 'dev-box-alpha',
      meta: {
        t: 'herdr',
        session: 'main',
        version: '0.14.0',
        workspaces: [
          {
            id: 'ws-1',
            label: 'corral',
            number: 1,
            status: 'active',
            focused: true,
            agents: [
              {
                pane_id: 'w1:p1',
                agent: 'claude',
                status: 'idle',
                title: '历史对话改造',
                since: nowMs - 30_000,
                cwd: WT_DIR,
                session: 'claude-live-001',
              },
              {
                pane_id: 'w2:p1',
                agent: 'opencode',
                status: 'idle',
                title: 'opencode sandbox',
                since: nowMs - 120_000,
                cwd: OPENCODE_DIR,
              },
            ],
          },
        ],
      },
    },
    {
      id: 'sess-h1-tmux',
      host_id: 1,
      host_name: 'dev-box-alpha',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'ops',
      display_name: 'ops',
      created_at: nowSec - 300,
      viewers: 0,
      cols: 120,
      rows: 40,
      title: 'dev-box-alpha',
      meta: { t: 'tmux', session: 'ops', session_id: '$1', workspaces: [] },
    },
  ]

  function handler(req, res) {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname

    if (p === '/api/__test/state' && req.method === 'POST') {
      void readBody(req).then((raw) => {
        const b = JSON.parse(raw || '{}')
        if (b.lang !== undefined) lang = b.lang
        if (b.theme !== undefined) theme = b.theme
        if (b.warningsMode !== undefined) warningsMode = b.warningsMode
        if (b.delayNextListMs !== undefined) delayNextListMs = b.delayNextListMs
        if (b.delayNextBodyMs !== undefined) delayNextBodyMs = b.delayNextBodyMs
        if (b.failNextList !== undefined) failNextList = b.failNextList
        if (b.failNextBody !== undefined) failNextBody = b.failNextBody
        if (b.holdAuto !== undefined) holdAuto = b.holdAuto
        if (b.holdMore !== undefined) holdMore = b.holdMore
        if (b.holdBody !== undefined) holdBody = b.holdBody
        if (b.holdPreviewId !== undefined) holdPreviewId = b.holdPreviewId
        if (b.tailOnlyToolsId !== undefined) tailOnlyToolsId = b.tailOnlyToolsId
        if (b.bodyWarnEmpty !== undefined) bodyWarnEmpty = b.bodyWarnEmpty
        if (b.release) {
          const list = heldResolvers[b.release] || []
          heldResolvers[b.release] = []
          for (const fn of list) fn()
        }
        if (b.clearRequests) requests.length = 0
        seq++
        sendJson(res, { ok: true, seq })
      })
      return
    }
    if (p === '/api/__test/requests') {
      return sendJson(res, { requests })
    }

    const me = { id: 1, username: 'sam', display_name: 'Sam', role: 'admin', must_change_password: false }
    if (p === '/api/bootstrap') {
      return sendJson(res, {
        version: '0.2.0-test',
        commit: 'deadbeef',
        local_login: true,
        oidc_enabled: false,
        default_language: lang,
        herdr_install: true,
        exited_agents: false,
        user: me,
      })
    }
    if (p === '/api/me') return sendJson(res, me)
    if (p === '/api/me/settings') {
      return sendJson(res, { seq, prefs: { lang, theme, onboardingDismissed: true } })
    }
    if (p === '/api/me/webhooks' || p === '/api/me/tokens' || p === '/api/credentials' || p === '/api/shared') {
      return sendJson(res, [])
    }
    if (p === '/api/hosts') return sendJson(res, hosts)
    if (p === '/api/sessions') return sendJson(res, sessions)
    if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
    if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })

    const mSess = /^\/api\/sessions\/([^/]+)\/(.+)$/.exec(p)
    if (mSess) {
      const sid = decodeURIComponent(mSess[1])
      const rest = mSess[2]

      if (rest === 'agent-launch-info') {
        return sendJson(res, {
          dir_exists: true,
          dir_status: 'ok',
          agents: { claude: 'ok', codex: 'ok', devin: 'ok', opencode: 'ok', agy: 'ok' },
          recent_dirs: [WT_DIR, REPO_MAIN],
        })
      }

      if (rest === 'agent-models') {
        return sendJson(res, { models: [], source: 'detected', can_refresh: false, cached_at: nowSec, stale: false })
      }

      if (rest === 'agent-sessions') {
        const q = (url.searchParams.get('q') || '').trim().toLowerCase()
        const kindParam = (url.searchParams.get('kind') || '').trim()
        const project = (url.searchParams.get('project') || '').trim()
        const auto = url.searchParams.get('auto') === '1'
        const cursor = url.searchParams.get('cursor') || ''
        const since = Number(url.searchParams.get('since') || '0')
        const until = Number(url.searchParams.get('until') || '0')

        requests.push({ kind: 'list', sid, q, kindParam, project, auto, cursor, since, until })

        if (!auto && !cursor && failNextList) {
          failNextList = false
          return sendJson(res, { error: 'host_error', message: 'simulated list failure' }, 502)
        }

        const reply = () => {
          if (res.writableEnded) return
          if (auto) {
            const autoList = sid === 'sess-h1-tmux' ? AUTO_ITEMS_SESS2 : AUTO_ITEMS
            return sendJson(res, {
              sessions: autoList,
              projects: PROJECTS,
              checked: autoList.length,
              oldest: autoList[autoList.length - 1].modified,
              more: false,
              auto_count: autoList.length,
              warnings: [],
            })
          }

          let pool = cursor === 'page2' ? PAGE2 : PAGE1
          if (kindParam) {
            const ks = new Set(kindParam.split(',').filter(Boolean))
            pool = pool.filter((x) => ks.has(x.kind))
          }
          if (project) {
            pool = pool.filter((x) => (x.repo || x.dir) === project)
          }
          if (since > 0) pool = pool.filter((x) => x.modified >= since)
          if (until > 0) pool = pool.filter((x) => x.modified <= until)
          if (q) {
            const toks = q.split(/\s+/).filter(Boolean)
            pool = pool.filter((x) => {
              const hay = `${x.title || ''} ${x.first || ''} ${x.last || ''} ${x.dir} ${x.repo || ''} ${x.worktree || ''} ${x.id}`.toLowerCase()
              return toks.every((tok) => hay.includes(tok))
            })
          }

          const hasMore = !cursor && !kindParam && !project && since === 0 && until === 0
          const warnings =
            warningsMode === 'missing_tools'
              ? [
                  { kind: 'codex', code: 'sqlite3_missing' },
                  { kind: 'opencode', code: 'db_error' },
                ]
              : []

          sendJson(res, {
            sessions: pool,
            projects: PROJECTS,
            oldest: nowMs - (cursor === 'page2' ? 14 : 5) * 86400_000,
            more: hasMore,
            next: hasMore ? 'page2' : '',
            auto_count: sid === 'sess-h1-tmux' ? AUTO_ITEMS_SESS2.length : 1464,
            warnings,
          })
        }

        if (auto && holdAuto) {
          holdAuto = false
          heldResolvers.auto.push(reply)
        } else if (cursor && holdMore) {
          holdMore = false
          heldResolvers.more.push(reply)
        } else if (delayNextListMs > 0) {
          const d = delayNextListMs
          delayNextListMs = 0
          setTimeout(reply, d)
        } else {
          reply()
        }
        return
      }

      if (rest === 'agent-sessions/search') {
        const q = (url.searchParams.get('q') || '').trim()
        const cursor = url.searchParams.get('cursor') || ''
        requests.push({ kind: 'body-search', sid, q, cursor })
        if (failNextBody) {
          failNextBody = false
          return sendJson(res, { error: 'host_error', message: 'simulated host body search failure' }, 502)
        }
        if (bodyWarnEmpty) {
          return sendJson(res, {
            hits: [],
            checked: 12,
            oldest: nowMs - 2 * 86400_000,
            more: false,
            next: '',
            warnings: [{ kind: 'codex', code: 'db_error' }],
          })
        }
        if (q === 'DEEP_NEEDLE') {
          // Nothing in the first two parts of the search; the third has it.
          const part = cursor === 'deep3' ? 3 : cursor === 'deep2' ? 2 : 1
          return setTimeout(() => {
            if (res.writableEnded) return
            sendJson(res, {
              hits: part === 3 ? BODY_HITS_BATCH1 : [],
              checked: part,
              oldest: nowMs - part * 86400_000,
              more: true,
              next: `deep${part + 1}`,
              warnings: [],
            })
          }, part === 1 ? 0 : 600)
        }
        const hits = cursor === 'body2' ? [] : BODY_HITS_BATCH1
        const replyBody = () => {
          if (res.writableEnded) return
          sendJson(res, {
            hits,
            checked: cursor === 'body2' ? 240 : 120,
            oldest: nowMs - (cursor === 'body2' ? 30 : 12) * 86400_000,
            more: cursor !== 'body2',
            next: cursor !== 'body2' ? 'body2' : '',
            warnings: [],
          })
        }
        if (holdBody) {
          holdBody = false
          heldResolvers.body.push(replyBody)
        } else if (delayNextBodyMs > 0) {
          const d = delayNextBodyMs
          delayNextBodyMs = 0
          setTimeout(replyBody, d)
        } else {
          replyBody()
        }
        return
      }

      if (rest === 'agent-sessions/search/cancel' && req.method === 'POST') {
        requests.push({ kind: 'body-cancel', sid })
        return sendJson(res, { ok: true })
      }

      if (rest === 'agent-sessions/preview') {
        const id = url.searchParams.get('session') || url.searchParams.get('id') || ''
        const kind = url.searchParams.get('kind') || 'claude'
        const hitLoc = url.searchParams.get('hit_loc') || ''
        requests.push({ kind: 'preview', sid, id, agentKind: kind, hitLoc })
        const replyPreview = () => {
          if (res.writableEnded) return
          const item = ALL_BY_ID.get(`${kind}:${id}`)
          if (!item) {
            return sendJson(res, { id, kind, dir_exists: false, found: false })
          }
          const dirExists = item.dir !== DELETED_DIR
          if (tailOnlyToolsId && item.id === tailOnlyToolsId) {
            return sendJson(res, {
              id: item.id,
              kind: item.kind,
              title: item.title,
              dir: item.dir,
              repo: item.repo,
              worktree: item.worktree,
              dir_exists: dirExists,
              modified: item.modified,
              has_gap: true,
              tail_only_tools: true,
              first: { role: 'user', text: item.first || item.title },
              tail: [],
              found: true,
            })
          }
          return sendJson(res, {
            id: item.id,
            kind: item.kind,
            title: item.title,
            dir: item.dir,
            repo: item.repo,
            worktree: item.worktree,
            dir_exists: dirExists,
            modified: item.modified,
            turns: 14,
            omitted_turns: 10,
            has_gap: true,
            first: { role: 'user', text: item.first || item.title },
            tail: [
              { role: 'user', text: '把桌面端双栏和移动端底部面板的样式都走现有主题变量。' },
              {
                role: 'assistant',
                text: [
                  '已完成 **桌面 940 双栏** 与 900px 以下单栏预览页切换，所有颜色均使用 CSS 变量：',
                  '',
                  '- 浅色与深色主题共享 `term-vars` 变量',
                  '- 超长标记测试：`' + 'very_long_identifier_segment_'.repeat(6) + 'end`',
                  '',
                  '```bash',
                  'sqlite3 /home/dev/projects/corral/state_5.sqlite "PRAGMA table_info(threads);" --header --column --verbose-diagnostics-flag-for-wide-code-block-overflow-check-1234567890-abcdef',
                  '```',
                  '',
                  '参考 [设计文档](https://docs.example/history) 与 ![预览截图](https://img.example/remote-should-not-load.png) [坏链接](javascript:alert(1))',
                ].join('\n'),
              },
              {
                role: 'assistant',
                truncated: true,
                text: [
                  '截断消息中的代码块检查：',
                  '',
                  '```bash',
                  'echo complete_cmd',
                  '```',
                  '',
                  '```bash',
                  'echo truncated_tail_without_closing_fence…',
                ].join('\n'),
              },
              { role: 'user', text: item.last || '确认所有 5 种智能体都可以预览和恢复。' },
            ],
            hit_context: hitLoc
              ? [
                  { role: 'user', text: '旧版 Codex 的 SQLite 表里可能没有 thread_source 字段怎么办？' },
                  {
                    role: 'assistant',
                    text: [
                      '在旧版数据库里没有 **thread_source** 列，必须先执行检查再拼接 `SELECT` 语句：',
                      '',
                      '```sql',
                      'PRAGMA table_info(threads); -- verify thread_source column before selecting',
                      '```',
                    ].join('\n'),
                    is_hit: true,
                  },
                  { role: 'user', text: '很好，顺便把单元测试里旧 schema 的用例也补上。' },
                ]
              : undefined,
            found: true,
          })
        }
        if (holdPreviewId && id === holdPreviewId) {
          holdPreviewId = ''
          heldResolvers.preview.push(replyPreview)
        } else {
          replyPreview()
        }
        return
      }

      if (rest === 'agents' && req.method === 'POST') {
        void readBody(req).then((raw) => {
          const body = JSON.parse(raw || '{}')
          requests.push({ kind: 'start-agent', sid, body })
          sendJson(res, { pane: 'w9:p1', prompt_sent: Boolean(body.first) })
        })
        return
      }
    }

    return sendJson(res, {})
  }

  return { handler, requests }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  const msg = 'test-history-dialog-e2e: skipped (requires headless Chromium + Node 22+ WebSocket)'
  if (requireBrowser) {
    console.error(msg)
    process.exit(1)
  }
  console.log(msg)
  process.exit(0)
}

const serveDir = await appDist()
const cacheBase = join(webDir, 'node_modules', '.cache', 'history-dialog-e2e')
mkdirSync(cacheBase, { recursive: true })
const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
if (shotsDirArg) mkdirSync(shotsDirArg, { recursive: true })

const staticCache = new Map()
const readStaticCached = (filePath) => {
  let buf = staticCache.get(filePath)
  if (!buf) {
    buf = readFileSync(filePath)
    staticCache.set(filePath, buf)
  }
  return buf
}

const { handler: apiHandler } = createMockServer()
const server = http.createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  if (url.pathname.startsWith('/api/')) return apiHandler(req, res)
  let filePath = join(serveDir, url.pathname === '/' ? 'index.html' : url.pathname)
  if (!existsSync(filePath) || extname(filePath) === '') filePath = join(serveDir, 'index.html')
  const ext = extname(filePath)
  const isHashedAsset = url.pathname.startsWith('/assets/')
  res.writeHead(200, {
    'Content-Type': MIME[ext] || 'application/octet-stream',
    'Cache-Control': isHashedAsset ? 'public, max-age=31536000, immutable' : 'no-store',
  })
  res.end(readStaticCached(filePath))
})
server.keepAliveTimeout = 120_000
server.headersTimeout = 125_000
await new Promise((r) => server.listen(0, '127.0.0.1', r))
const baseUrl = `http://127.0.0.1:${server.address().port}`

const proc = spawn(
  bin,
  [
    '--headless',
    '--disable-gpu',
    '--no-sandbox',
    ...testBrowserFlags,
    `--user-data-dir=${chromeUserDataDir}`,
    '--remote-debugging-port=0',
    'about:blank',
  ],
  { stdio: ['ignore', 'ignore', 'pipe'], detached: true },
)

const endBrowser = () => {
  killProcessGroupSync(proc)
}
process.once('exit', endBrowser)
for (const [sig, code] of [['SIGTERM', 143], ['SIGINT', 130], ['SIGHUP', 129]]) process.once(sig, () => process.exit(code))

const pollDelay = (ms) => new Promise((r) => setTimeout(r, ms))
let ws = null
let closeBrowserViaCDP = null

try {
  let chromeStderr = ''
  const wsUrl = await new Promise((resolveWs, rejectWs) => {
    const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${chromeStderr}`)), 60_000)
    proc.stderr.on('data', (chunk) => {
      chromeStderr = (chromeStderr + chunk.toString()).slice(-4096)
      const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(chromeStderr)
      if (m) {
        clearTimeout(timer)
        resolveWs(m[1])
      }
    })
    proc.on('exit', (code, sig) => {
      clearTimeout(timer)
      rejectWs(new Error(`Chromium exited early (code=${code} sig=${sig}): ${chromeStderr}`))
    })
  })

  const cdpPort = new URL(wsUrl).port
  const target = await waitPageTarget(cdpPort, 20_000)
  ws = new WebSocket(target.webSocketDebuggerUrl)
  await new Promise((resolveOpen, rejectOpen) => {
    ws.addEventListener('open', resolveOpen, { once: true })
    ws.addEventListener('error', rejectOpen, { once: true })
  })

  const pageTrouble = []
  let nextId = 1
  const pending = new Map()
  ws.addEventListener('message', (ev) => {
    const msg = JSON.parse(String(ev.data))
    if (msg.method === 'Runtime.exceptionThrown') {
      pageTrouble.push(msg.params.exceptionDetails?.exception?.description || msg.params.exceptionDetails?.text)
    }
    if (msg.id && pending.has(msg.id)) {
      const { resolve: resP, reject: rejP } = pending.get(msg.id)
      pending.delete(msg.id)
      if (msg.error) rejP(new Error(msg.error.message))
      else resP(msg.result)
    }
  })

  const cdp = (method, params = {}) =>
    new Promise((resP, rejP) => {
      const id = nextId++
      const timer = setTimeout(() => {
        if (pending.delete(id)) rejP(new Error(`CDP timeout: ${method}`))
      }, 15_000)
      pending.set(id, {
        resolve: (v) => {
          clearTimeout(timer)
          resP(v)
        },
        reject: (e) => {
          clearTimeout(timer)
          rejP(e)
        },
      })
      ws.send(JSON.stringify({ id, method, params }))
    })

  await cdp('Page.enable')
  await cdp('Runtime.enable')
  await cdp('DOM.enable')
  closeBrowserViaCDP = () => Promise.race([cdp('Browser.close').catch(() => {}), pollDelay(1000)])

  const evalJson = async (expr) => {
    const r = await cdp('Runtime.evaluate', { expression: expr, awaitPromise: true, returnByValue: true })
    if (r.exceptionDetails) {
      throw new Error(`Page eval error: ${r.exceptionDetails.text || JSON.stringify(r.exceptionDetails)}`)
    }
    return r.result?.value
  }

  const getRequests = async () => {
    const r = await fetch(`${baseUrl}/api/__test/requests`)
    return (await r.json()).requests
  }

  const setState = async (payload) => {
    await fetch(`${baseUrl}/api/__test/state`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    })
  }

  const waitFor = async (expr, label, timeoutMs = 15_000) => {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      if (await evalJson(`Boolean(${expr})`)) return
      await pollDelay(40)
    }
    const diag = await evalJson(`({
      text: document.body?.innerText?.slice(0, 400),
      active: document.activeElement?.tagName + '.' + document.activeElement?.className,
    })`).catch(() => null)
    throw new Error(`Timed out waiting for: ${label} (diag=${JSON.stringify(diag)} trouble=${JSON.stringify(pageTrouble.slice(-6))})`)
  }

  const dispatchKey = async ({ key, code, keyCode, modifiers = 0 }) => {
    await cdp('Input.dispatchKeyEvent', { type: 'rawKeyDown', key, code, windowsVirtualKeyCode: keyCode, nativeVirtualKeyCode: keyCode, modifiers })
    await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key, code, windowsVirtualKeyCode: keyCode, nativeVirtualKeyCode: keyCode, modifiers })
  }

  const setInputValue = async (selector, val) => {
    await evalJson(`(() => {
      const inp = document.querySelector(${JSON.stringify(selector)});
      if (!inp) throw new Error('missing input ' + ${JSON.stringify(selector)});
      inp.focus();
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, ${JSON.stringify(val)});
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)
  }

  const shot = async (name) => {
    if (!shotsDirArg) return
    await pollDelay(120)
    const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
    writeFileSync(join(shotsDirArg, `${name}.png`), Buffer.from(data, 'base64'))
  }

  const openHistory = async ({ lang, theme, width, height, mobile, warningsMode = 'none' }) => {
    await setState({ lang, theme, warningsMode, clearRequests: true })
    await cdp('Emulation.setDeviceMetricsOverride', {
      width,
      height,
      deviceScaleFactor: mobile ? 2 : 1,
      mobile,
    })
    await cdp('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
    await cdp('Emulation.setEmulatedMedia', {
      features: [
        { name: 'prefers-color-scheme', value: theme },
        { name: 'pointer', value: mobile ? 'coarse' : 'fine' },
        { name: 'hover', value: mobile ? 'none' : 'hover' },
      ],
    })
    await cdp('Page.navigate', { url: `${baseUrl}/agents` })
    await waitViewportReady(evalJson, width, height)
    await waitFor(`document.querySelector('.agents-list, .convo-empty, .wb-rail') !== null`, 'agents page ready')
    await evalJson(`window.dispatchEvent(new CustomEvent('corral:new-agent'))`)
    await waitFor(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`, 'NewAgentDialog opened')
    await evalJson(`(() => {
      const btn = document.querySelector('#new-agent-history-btn');
      if (btn) { btn.click(); return; }
      document.querySelectorAll('.new-agent .seg [role="tab"]')[1].click();
    })()`)
    await waitFor(`document.querySelectorAll('.hist-row').length >= 5`, 'History rows rendered')
    await pollDelay(80)
  }

  // Geometry & contrast audit helper run on every viewport/lang/theme combination
  const checkGeometry = async (label, { width, mobile, inPreview = false }) => {
    const g = await evalJson(`(() => {
      const dlg = document.querySelector('.new-agent-dialog, .new-agent-draft-pane');
      if (!dlg) return { ok: false, reason: 'no dialog' };
      const dlgRect = dlg.getBoundingClientRect();
      const body = dlg.querySelector('.hist-body');
      const bar = dlg.querySelector('.hist-bar');
      const foot = dlg.querySelector('.hist-foot');
      const pv = dlg.querySelector('.hist-pv');
      const overflowX = [];
      if (dlg.scrollWidth > dlg.clientWidth + 1) overflowX.push('dialog:' + dlg.scrollWidth + '>' + dlg.clientWidth);
      if (dlgRect.left < -1 || dlgRect.right > window.innerWidth + 1) {
        overflowX.push('dialog-bounds:' + Math.round(dlgRect.left) + '..' + Math.round(dlgRect.right) + ' vs ' + window.innerWidth);
      }
      if (body && body.scrollWidth > body.clientWidth + 1) overflowX.push('hist-body:' + body.scrollWidth + '>' + body.clientWidth);
      if (bar && bar.scrollWidth > bar.clientWidth + 1) overflowX.push('hist-bar:' + bar.scrollWidth + '>' + bar.clientWidth);
      if (foot && foot.scrollWidth > foot.clientWidth + 1) overflowX.push('hist-foot:' + foot.scrollWidth + '>' + foot.clientWidth);
      if (pv && pv.getClientRects().length > 0 && pv.scrollWidth > pv.clientWidth + 1) {
        overflowX.push('hist-pv:' + pv.scrollWidth + '>' + pv.clientWidth);
      }

      // Equal control height in filter bar on desktop (> 900)
      let barHeightDiff = 0;
      if (bar) {
        const searchRect = bar.querySelector('.hist-search')?.getBoundingClientRect();
        const fltRects = [...bar.querySelectorAll('.hist-dd')].map((el) => el.getBoundingClientRect());
        if (searchRect && fltRects.length === 3 && ${width > 900 ? 'true' : 'false'}) {
          const hs = [searchRect.height, ...fltRects.map((r) => r.height)];
          barHeightDiff = Math.max(...hs) - Math.min(...hs);
        }
      }

      // Check visible rows are not squished into tiny vertical strips
      const rows = [...dlg.querySelectorAll('.hist-row')].filter((el) => el.getClientRects().length > 0);
      const squished = [];
      for (const r of rows) {
        const tt = r.querySelector('.hist-row-tt');
        if (tt) {
          const rr = tt.getBoundingClientRect();
          if (rr.width < 60) squished.push('title-width:' + Math.round(rr.width));
        }
      }
      const pvTitle = dlg.querySelector('.hist-pv-title');
      if (pvTitle && pvTitle.getClientRects().length > 0) {
        const pr = pvTitle.getBoundingClientRect();
        if (pr.width < 120) squished.push('pv-title-width:' + Math.round(pr.width));
      }

      // Touch targets >= 44px on mobile (visual or ::after hit box)
      const tinyTouch = [];
      if (${mobile ? 'true' : 'false'}) {
        const targets = [
          ...dlg.querySelectorAll('.new-agent .seg [role="tab"], #new-agent-back-to-new-btn'),
          ...dlg.querySelectorAll('.hist-dd'),
          ...dlg.querySelectorAll('.hist-foot-acts button'),
          ...dlg.querySelectorAll('.hist-back'),
        ];
        for (const el of targets) {
          const r = el.getBoundingClientRect();
          if (r.width === 0 && r.height === 0) continue;
          const after = getComputedStyle(el, '::after');
          const hasAfter = after && after.content !== 'none' && after.position === 'absolute';
          const effectiveH = hasAfter ? Math.max(r.height, parseFloat(after.height) || r.height) : r.height;
          if (effectiveH < 43) {
            tinyTouch.push((el.className || el.tagName) + ':' + Math.round(r.width) + 'x' + Math.round(effectiveH));
          }
        }
      }

      return {
        ok: true,
        rowCount: rows.length,
        overflowX,
        barHeightDiff,
        squished,
        tinyTouch,
        hasPreview: Boolean(dlg.querySelector('.hist-pv')),
      };
    })()`)

    assert.equal(g.ok, true, `${label}: dialog missing`)
    assert.deepEqual(g.overflowX, [], `${label}: horizontal overflow detected: ${JSON.stringify(g.overflowX)}`)
    assert.ok(g.barHeightDiff <= 1.5, `${label}: filter bar heights differ by ${g.barHeightDiff}px`)
    assert.deepEqual(g.squished, [], `${label}: squished row titles: ${JSON.stringify(g.squished)}`)
    assert.deepEqual(g.tinyTouch, [], `${label}: touch targets < 44px: ${JSON.stringify(g.tinyTouch)}`)
    if (inPreview) {
      assert.equal(g.hasPreview, true, `${label}: preview pane should be visible`)
    }
  }

  // =========================================================================
  // 1. Desktop functional & keyboard walkthrough (1440x900, zh-CN, light)
  // =========================================================================
  await openHistory({ lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false, warningsMode: 'none' })
  await waitFor(`Boolean(document.querySelector('.hist-pv-a .md-code pre'))`, 'assistant markdown rendered in preview')
  await checkGeometry('1440-zh-light-list', { width: 1440, mobile: false, inPreview: true })
  const pvMdCheck = await evalJson(`(() => {
    const a = document.querySelector('.hist-pv-a');
    if (!a) return { ok: false, reason: 'missing .hist-pv-a' };
    const text = a.textContent || '';
    const pre = a.querySelector('.md-code pre');
    return {
      ok: true,
      hasStrong: Boolean(a.querySelector('strong')),
      hasList: Boolean(a.querySelector('ul li')),
      hasCodePre: Boolean(pre),
      codeScrollable: Boolean(pre && pre.scrollWidth > pre.clientWidth),
      rawStars: text.includes('**桌面'),
      rawFence: text.includes('\`\`\`bash'),
      imgCount: a.querySelectorAll('img').length,
      badLinks: [...a.querySelectorAll('a')].filter((el) => (el.getAttribute('href') || '').startsWith('javascript:')).length,
      safeLinkCount: [...a.querySelectorAll('a')].filter((el) => (el.getAttribute('href') || '').startsWith('https://')).length,
    };
  })()`)
  assert.equal(pvMdCheck.ok, true)
  assert.equal(pvMdCheck.hasStrong, true, 'preview assistant message must render bold as <strong>')
  assert.equal(pvMdCheck.hasList, true, 'preview assistant message must render lists as <ul><li>')
  assert.equal(pvMdCheck.hasCodePre, true, 'preview assistant message must render fenced code blocks')
  assert.equal(pvMdCheck.codeScrollable, true, 'wide code block must scroll horizontally inside <pre> instead of expanding container')
  assert.equal(pvMdCheck.rawStars, false, 'preview must not show raw ** Markdown markers')
  assert.equal(pvMdCheck.rawFence, false, 'preview must not show raw ```bash fences')
  assert.equal(pvMdCheck.imgCount, 0, 'preview must never render <img> tags (no remote image auto-load)')
  assert.equal(pvMdCheck.badLinks, 0, 'preview must reject javascript: links')
  assert.ok(pvMdCheck.safeLinkCount >= 2, 'preview must render safe https links and image-as-link')
  await shot('1440-zh-light-list')

  // Verify tab names (or draft back-to-new header), 5 agents (no pi), worktree formatting, running vs maybe-running pills
  const basic = await evalJson(`(() => {
    const isDraft = Boolean(document.querySelector('.new-agent-draft-pane'));
    const segTabs = [...document.querySelectorAll('.new-agent .seg [role="tab"]')].map((e) => e.textContent.trim());
    const draftHeader = isDraft
      ? [
          document.querySelector('#new-agent-back-to-new-btn')?.textContent?.trim() || '',
          document.querySelector('.new-agent-draft-back-title')?.textContent?.trim() || '',
        ]
      : null;
    return {
      isDraft,
      tabs: isDraft ? draftHeader : segTabs,
      rowCount: document.querySelectorAll('.hist-row').length,
      firstProj: document.querySelector('.hist-row .hist-row-proj')?.textContent?.trim(),
      runningPills: [...document.querySelectorAll('.hist-run-pill')].map((e) => e.textContent.trim()),
      primaryText: document.querySelector('.hist-foot-acts button[type="submit"]')?.textContent?.trim(),
      targetText: document.querySelector('.hist-foot-target')?.textContent?.trim(),
      autoToggle: document.querySelector('.hist-auto-btn')?.textContent?.trim(),
      loadMoreText: document.querySelector('.hist-more-btn')?.textContent?.trim(),
      hasCopyBtn: Boolean(document.querySelector('.hist-pv-copy')),
    };
  })()`)
  assert.deepEqual(basic.tabs, ['新建对话', '历史对话'])
  assert.equal(basic.rowCount, 5)
  assert.ok(basic.firstProj.includes('corral-monorepo-workspace') && basic.firstProj.includes('wt-historical-conversations-redesign'), `worktree label: ${basic.firstProj}`)
  assert.deepEqual(basic.runningPills, ['运行中', '可能运行中'])
  // First item is running exact match -> primary button is "打开"
  assert.equal(basic.primaryText, '打开')
  assert.ok(basic.targetText.includes('dev-box-alpha') && basic.targetText.includes('main'), `footer target: ${basic.targetText}`)
  assert.ok(basic.autoToggle.includes('1464'), `auto toggle count: ${basic.autoToggle}`)
  assert.ok(basic.loadMoreText.includes('加载更早'), `load more button: ${basic.loadMoreText}`)
  assert.equal(basic.hasCopyBtn, true, 'preview copy dir button must exist')

  // Expand automated conversations section
  await evalJson(`document.querySelector('.hist-auto-btn').click()`)
  await waitFor(`document.querySelectorAll('.hist-auto-list .hist-row').length === 2`, 'auto conversations expanded')
  // Collapse auto conversations again
  await evalJson(`document.querySelector('.hist-auto-btn').click()`)
  await waitFor(`document.querySelectorAll('.hist-auto-list .hist-row').length === 0`, 'auto conversations collapsed')

  // Load page 2 pagination without duplicates
  await evalJson(`document.querySelector('.hist-more-btn').click()`)
  await waitFor(`document.querySelectorAll('.hist-row').length === 6`, 'page 2 appended')

  // Select row 2 (Codex) via ArrowDown -> preview updates, Copy & Resume button shown
  await evalJson(`document.querySelector('.hist-row').focus()`)
  await dispatchKey({ key: 'ArrowDown', code: 'ArrowDown', keyCode: 40 })
  await waitFor(`document.querySelector('.hist-pv-title')?.textContent?.includes('state_5.sqlite')`, 'ArrowDown selected Codex row')
  assert.equal(await evalJson(`document.querySelector('.hist-foot-acts button[type="submit"]')?.textContent?.trim()`), '继续这个对话')
  const hasCodexForkBtn = await evalJson(`[...document.querySelectorAll('.hist-foot-acts button[type="button"]')].some((b) => b.textContent.includes('复制一份'))`)
  assert.equal(hasCodexForkBtn, true, 'Codex must show Copy & resume button')

  // Click Copy & resume -> inline optional message box opens; Esc closes it without closing dialog
  await evalJson(`[...document.querySelectorAll('.hist-foot-acts button[type="button"]')].find((b) => b.textContent.includes('复制一份')).click()`)
  await waitFor(`Boolean(document.querySelector('.hist-fork-box textarea'))`, 'inline fork composer opened')
  await shot('1440-zh-light-fork')
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.hist-fork-box')`, 'Esc closed fork box')
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), true, 'dialog stays open after Esc closes fork box')

  // Select row 3 (OpenCode maybe-running) -> NO copy button, explanatory hint shown;
  // clicking Continue shows inline confirmation instead of launching immediately (#18)
  await setState({ clearRequests: true })
  await evalJson(`document.querySelectorAll('.hist-row')[2].click()`)
  await waitFor(`document.querySelector('.hist-pv-title')?.textContent?.includes('OpenCode')`, 'OpenCode selected')
  const hasOpenCodeForkBtn = await evalJson(`[...document.querySelectorAll('.hist-foot-acts button[type="button"]')].some((b) => b.textContent.includes('复制一份'))`)
  assert.equal(hasOpenCodeForkBtn, false, 'OpenCode must NOT show Copy & resume button')
  assert.equal(await evalJson(`Boolean(document.querySelector('.hist-pv-notice.is-warn'))`), true, 'OpenCode maybe-running note shown')
  await evalJson(`document.querySelector('.hist-foot-acts button[type="submit"]').click()`)
  await waitFor(`Boolean(document.querySelector('.hist-maybe-confirm'))`, 'inline maybe-running confirm shown (#18)')
  const maybeInfo = await evalJson(`({
    dialogs: document.querySelectorAll('.dialog').length,
    btns: [...document.querySelectorAll('.hist-maybe-confirm-acts button')].map((b) => b.textContent.trim()),
  })`)
  assert.ok(maybeInfo.dialogs <= 1, 'inline maybe-running confirm must NOT open a second modal (#18)')
  assert.ok(maybeInfo.btns.some((b) => b.includes('打开正在运行的窗口')), `expected open running pane btn: ${JSON.stringify(maybeInfo.btns)}`)
  assert.ok(maybeInfo.btns.some((b) => b.includes('仍然继续')), `expected continue anyway btn: ${JSON.stringify(maybeInfo.btns)}`)
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'first click on maybe-running must NOT launch (#18)')
  await shot('1440-zh-light-maybe-confirm')
  // Esc dismisses inline confirmation without closing the dialog
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.hist-maybe-confirm')`, 'Esc dismissed maybe-running confirm')
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), true, 'dialog stays open after Esc dismisses maybe confirm')

  // Select row 4 (Devin deleted dir) -> shows deleted dir notice, disables resume, keeps preview readable
  await evalJson(`document.querySelectorAll('.hist-row')[3].click()`)
  await waitFor(`document.querySelector('.hist-pv-notice.is-warn')?.textContent?.includes('原目录已不存在')`, 'deleted dir notice shown')
  assert.equal(await evalJson(`document.querySelector('.hist-foot-acts button[type="submit"]').disabled`), true, 'resume must be disabled for deleted dir')
  assert.equal(await evalJson(`document.querySelectorAll('.hist-pv-u, .hist-pv-a').length >= 2`), true, 'preview messages remain readable when dir deleted')

  // Finding #10: returning to a cached preview cancels & ignores a delayed in-flight preview
  await evalJson(`document.querySelectorAll('.hist-row')[0].click()`)
  await waitFor(`document.querySelector('.hist-pv-title')?.textContent?.includes('双栏预览')`, 'row 1 preview cached')
  await setState({ holdPreviewId: 'agy-hist-005' })
  await evalJson(`document.querySelectorAll('.hist-row')[4].click()`)
  await pollDelay(60)
  await evalJson(`document.querySelectorAll('.hist-row')[0].click()`)
  await waitFor(`document.querySelector('.hist-pv-title')?.textContent?.includes('双栏预览')`, 'row 1 cached preview restored')
  await setState({ release: 'preview' })
  await pollDelay(120)
  assert.ok(
    await evalJson(`document.querySelector('.hist-pv-title')?.textContent?.includes('双栏预览')`),
    'stale delayed preview must NOT overwrite cached preview (#10)',
  )

  // Finding #21: re-selecting the already-selected target session is a no-op (does not clear list)
  await setState({ clearRequests: true })
  await evalJson(`document.querySelector('.hist-target-btn').click()`)
  await waitFor(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length >= 2`, 'target session menu open')
  await evalJson(`document.querySelectorAll('[role="menu"] [role="menuitem"]')[0].click()`)
  await pollDelay(120)
  assert.equal((await getRequests()).filter((r) => r.kind === 'list').length, 0, 're-selecting active target session must not reload list (#21)')
  assert.equal(await evalJson(`document.querySelectorAll('.hist-row').length >= 5`), true, 'list stays intact after re-selecting active target session (#21)')

  // Finding #1 & #9: primary button NEVER morphs on focus/blur; Enter in search box ONLY triggers body search (even double Enter)
  await setState({ clearRequests: true, delayNextListMs: 250 })
  await setInputValue('.hist-search input', 'PRAGMA')
  // Immediately after typing, previous list stays visible (never flashes empty state)
  assert.equal(await evalJson(`document.querySelectorAll('.hist-row').length >= 1`), true, 'must not flash empty while typing')
  const primaryWhileSearch = await evalJson(`document.querySelector('.hist-foot-acts button[type="submit"]')?.textContent?.trim()`)
  assert.ok(!primaryWhileSearch.includes('正文'), `primary button must NEVER morph into body search (#1): ${primaryWhileSearch}`)
  // Dedicated body CTA button must be type="button"
  await waitFor(`Boolean(document.querySelector('.hist-body-cta'))`, 'dedicated body search CTA rendered')
  assert.equal(await evalJson(`document.querySelector('.hist-body-cta').type`), 'button', 'body search CTA must be type=button (#1)')
  assert.deepEqual(
    await evalJson(`({
      starts: [...document.querySelectorAll('.hist-list button')].filter((b) => b.textContent.includes('在对话正文里查找')).length,
      heading: Boolean(document.querySelector('.hist-day-body')),
    })`),
    { starts: 1, heading: false },
    'before the text search: one way to start it, and no "0 found" heading',
  )

  // Rapid double Enter inside search input -> runs body search, ZERO agent launches (#9)
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.hist-day-body')) && document.querySelectorAll('.hist-row .hist-row-t2 .hist-mark').length >= 1`, 'body hits rendered with highlights')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'double Enter in search box must NEVER launch agent (#9)')

  // Verify E19 at 1440px: body hit <mark class="hist-mark"> inside .hist-row-t2 is completely visible (not clipped)
  const checkMarkVisible = async (vpLabel) => {
    const res = await evalJson(`(() => {
      const t2s = [...document.querySelectorAll('.hist-row .hist-row-t2')].filter((el) => el.querySelector('.hist-mark') && el.getClientRects().length > 0);
      if (t2s.length === 0) return { ok: false, reason: 'no visible marked snippet rows' };
      const clipped = [];
      for (const t2 of t2s) {
        const pr = t2.getBoundingClientRect();
        const mk = t2.querySelector('.hist-mark');
        const mr = mk.getBoundingClientRect();
        if (mr.width <= 0 || mr.left < pr.left - 1 || mr.right > pr.right + 1) {
          clipped.push({ text: mk.textContent, mr: [Math.round(mr.left), Math.round(mr.right)], pr: [Math.round(pr.left), Math.round(pr.right)] });
        }
      }
      return { ok: clipped.length === 0, count: t2s.length, clipped };
    })()`)
    assert.equal(res.ok, true, `${vpLabel}: body hit <mark> clipped or missing (E19): ${JSON.stringify(res)}`)
  }
  await checkMarkVisible('1440px')

  // Task A: search result row explains why it matched (first message, multi-token, title-all, dir, ID)
  await setInputValue('.hist-search input', 'sdk-cli')
  await waitFor(`document.querySelectorAll('.hist-row').length === 1 && document.querySelector('.hist-row .hist-row-t2 .hist-mark')?.textContent === 'sdk-cli'`, 'first-message hit shown and highlighted')
  const firstHitRow = await evalJson(`({
    t2: document.querySelector('.hist-row .hist-row-t2')?.textContent || '',
    prefix: document.querySelector('.hist-row .hist-row-k-first')?.textContent || '',
    mark: document.querySelector('.hist-row .hist-row-t2 .hist-mark')?.textContent || '',
  })`)
  assert.equal(firstHitRow.prefix, '开头：', `first-message hit must show 开头： prefix, got ${JSON.stringify(firstHitRow)}`)
  assert.equal(firstHitRow.mark, 'sdk-cli')
  await checkMarkVisible('1440px-first-hit')

  // Multi-token split across title and first message -> both highlighted
  await setInputValue('.hist-search input', '双栏 sdk-cli')
  await waitFor(`document.querySelectorAll('.hist-row').length === 1 && document.querySelector('.hist-row .hist-row-tt .hist-mark') && document.querySelector('.hist-row .hist-row-t2 .hist-mark')`, 'multi-token split highlights both title and first message')
  const multiHitRow = await evalJson(`({
    ttMark: document.querySelector('.hist-row .hist-row-tt .hist-mark')?.textContent || '',
    t2Mark: document.querySelector('.hist-row .hist-row-t2 .hist-mark')?.textContent || '',
    prefix: document.querySelector('.hist-row .hist-row-k-first')?.textContent || '',
  })`)
  assert.equal(multiHitRow.ttMark, '双栏')
  assert.equal(multiHitRow.t2Mark, 'sdk-cli')
  assert.equal(multiHitRow.prefix, '开头：')

  // Title contains all tokens -> keep showing last message without 开头： prefix
  await setInputValue('.hist-search input', '双栏 检索')
  await waitFor(`document.querySelectorAll('.hist-row').length === 1 && !document.querySelector('.hist-row .hist-row-k-first') && document.querySelector('.hist-row .hist-row-t2')?.textContent?.includes('watchdog')`, 'title-all keeps last message')

  // Dir parent segment hit -> dir row highlights matched directory segment
  await setInputValue('.hist-search input', 'corral-wt')
  await waitFor(`document.querySelectorAll('.hist-row').length === 1 && document.querySelector('.hist-row .hist-row-t3 .hist-mark')?.textContent === 'corral-wt'`, 'dir parent hit highlighted in dir row')

  // Round 3 Item 1: Enter on a link inside preview must NOT launch a session
  await setState({ clearRequests: true })
  await waitFor(`Boolean(document.querySelector('.hist-pv-a a[href="https://docs.example/history"]'))`, 'preview link rendered')
  await evalJson(`(() => {
    const a = document.querySelector('.hist-pv-a a[href="https://docs.example/history"]');
    a.addEventListener('click', (ev) => ev.preventDefault(), { once: true });
    a.focus();
  })()`)
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  assert.equal(await evalJson(`Boolean(document.querySelector('.new-agent-dialog, .new-agent-draft-pane'))`), true, 'Enter on preview link must keep dialog open (Item 1)')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'Enter on preview link must NEVER launch session (Item 1)')

  // Round 3 Item 3: Truncated assistant message hides copy button on unclosed trailing code fence
  const truncCopyInfo = await evalJson(`(() => {
    const boxes = [...document.querySelectorAll('.hist-pv-a')].filter((el) => el.textContent.includes('truncated_tail_without_closing_fence'));
    if (boxes.length !== 1) return { ok: false, count: boxes.length };
    const codeBlocks = [...boxes[0].querySelectorAll('.md-code')];
    return {
      ok: true,
      blocks: codeBlocks.length,
      firstHasCopy: Boolean(codeBlocks[0]?.querySelector('.md-code-copy')),
      secondHasCopy: Boolean(codeBlocks[1]?.querySelector('.md-code-copy')),
    };
  })()`)
  assert.equal(truncCopyInfo.ok, true, `truncated message box missing: ${JSON.stringify(truncCopyInfo)}`)
  assert.equal(truncCopyInfo.blocks, 2)
  assert.equal(truncCopyInfo.firstHasCopy, true, 'earlier closed code block must keep copy button (Item 3)')
  assert.equal(truncCopyInfo.secondHasCopy, false, 'unclosed trailing code block in truncated message must hide copy button (Item 3)')

  // Round 3 Item 7: Match in Markdown link URL target shows and highlights .md-link-hit in preview
  await setInputValue('.hist-search input', 'history')
  await waitFor(`Boolean(document.querySelector('.hist-pv-a .md-link-hit .hist-mark'))`, 'Item 7: matched link target highlighted in preview')
  const linkHitText = await evalJson(`document.querySelector('.hist-pv-a .md-link-hit .hist-mark')?.textContent || ''`)
  assert.equal(linkHitText.toLowerCase(), 'history', `expected history highlight in .md-link-hit, got ${linkHitText}`)

  // Conversation ID hit -> dir row highlights matched ID
  await setInputValue('.hist-search input', 'live-001')
  await waitFor(`document.querySelectorAll('.hist-row').length === 1 && document.querySelector('.hist-row .hist-row-t3 .hist-mark')?.textContent === 'live-001'`, 'conversation ID hit highlighted in dir row')

  // Restore PRAGMA query for subsequent body hit assertions
  await setInputValue('.hist-search input', 'PRAGMA')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.hist-day-body')) && document.querySelectorAll('.hist-row .hist-row-t2 .hist-mark').length >= 1`, 'PRAGMA body hits restored')

  // Verify search progress footer says "已查 … 还有更早的" + "继续查找"
  const searchState = await evalJson(`({
    progress: document.querySelector('.hist-foot-info')?.textContent?.trim(),
    hasContBtn: Boolean(document.querySelector('.hist-foot-info .hist-lnk')),
  })`)
  assert.ok(searchState.progress.includes('已查') && searchState.progress.includes('还有更早'), `progress text: ${searchState.progress}`)
  assert.equal(searchState.hasContBtn, true, 'Continue searching button present')

  // Click the body hit row -> preview displays hit_context with Markdown + code-block search highlights
  await evalJson(`(() => {
    const bodyRows = [...document.querySelectorAll('.hist-row')];
    bodyRows[bodyRows.length - 1].click();
  })()`)
  await waitFor(`Boolean(document.querySelector('.hist-pv-hit-box .is-hit .md-code pre .hist-mark'))`, 'preview renders hit_context with highlighted code block')
  await checkGeometry('1440-zh-light-search-preview', { width: 1440, mobile: false, inPreview: true })
  await shot('1440-zh-light-search')

  // Check highlight contrast in light theme
  const lightMarkColors = await evalJson(`(() => {
    const m = document.querySelector('.hist-mark');
    const cs = getComputedStyle(m);
    return { fg: cs.color, bg: cs.backgroundColor };
  })()`)
  assert.notEqual(lightMarkColors.fg, lightMarkColors.bg, 'highlight fg and bg must differ in light mode')

  // A part of the search that finds nothing is followed by the next one without a click,
  // until something is found; the date and the number shown are those of the text search.
  await setState({ clearRequests: true })
  await setInputValue('.hist-search input', 'DEEP_NEEDLE')
  await waitFor(`Boolean(document.querySelector('.hist-body-cta'))`, 'text search offered for DEEP_NEEDLE')
  await evalJson(`document.querySelector('.hist-body-cta').click()`)
  await waitFor(`/正在.*已查/.test(document.querySelector('.hist-foot-info')?.textContent || '')`, 'how far it has come is shown during the search')
  await waitFor(`document.querySelector('.hist-foot-info')?.textContent?.includes('的 3 个对话，还有更早的')`, 'search went on by itself to the part with the hit')
  assert.deepEqual(
    (await getRequests()).filter((r) => r.kind === 'body-search').map((r) => r.cursor),
    ['', 'deep2', 'deep3'],
    'must go on while nothing is found, and stop once something is',
  )

  // Round 3 New #10: When listMore=true, stopping OR failing body search must STILL
  // keep the summary list's Continue button available so summary pagination still works!
  await setState({ clearRequests: true, delayNextBodyMs: 2500 })
  await setInputValue('.hist-search input', 'PRAGMA_LISTMORE')
  await waitFor(`document.querySelector('.hist-foot-info')?.textContent?.includes('已查到')`, 'date-only list progress rendered (II.4)')
  await evalJson(`document.querySelector('.hist-body-cta').click()`)
  await waitFor(`document.querySelector('.hist-day-body .hist-lnk')?.textContent?.includes('停止')`, 'body search started for New #10')
  await evalJson(`document.querySelector('.hist-day-body .hist-lnk').click()`)
  await waitFor(`document.querySelector('.hist-status')?.textContent?.includes('已停止')`, 'stopped body search notice shown (#8/New #10)')
  assert.equal(
    await evalJson(`Boolean(document.querySelector('.hist-foot-info .hist-lnk'))`),
    true,
    'Round 3 New #10 failed: Continue button must remain available for listMore after stopping body search',
  )
  // Also verify failed body search keeps list Continue working and actually loads page 2!
  await setState({ failNextBody: true })
  await evalJson(`document.querySelector('.hist-body-cta').click()`)
  await waitFor(`Boolean(document.querySelector('.hist-status.err'))`, 'body search error rendered (New #10)')
  assert.equal(
    await evalJson(`Boolean(document.querySelector('.hist-foot-info .hist-lnk'))`),
    true,
    'Round 3 New #10 failed: Continue button must remain available for listMore after body search error',
  )
  await setState({ clearRequests: true })
  await waitFor(`document.querySelector('.hist-foot-info .hist-lnk')`, 'search settled, with its continue button')
  await evalJson(`document.querySelector('.hist-foot-info .hist-lnk').click()`)
  await waitFor(`!document.querySelector('.hist-foot-info .hist-lnk')`, 'summary list page 2 fetched after body search error (New #10)')
  assert.ok((await getRequests()).some((r) => r.kind === 'list' && r.cursor === 'page2'), 'Continue after body error must request list page2')

  // Round 3 New #11: List fails while body search is in-flight -> clicking list Retry must NOT
  // discard the in-flight body search or leave bodyBusy stuck!
  await setState({ clearRequests: true, failNextList: true, holdBody: true })
  await setInputValue('.hist-search input', 'PRAGMA_RETRY11')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.new-agent-search-err button'))`, 'list error retry button rendered (New #11)')
  await waitFor(`document.querySelector('.hist-day-body .hist-lnk')?.textContent?.includes('停止')`, 'body search still in-flight (New #11)')
  // Retry the failed list while body search is still pending!
  await evalJson(`document.querySelector('.new-agent-search-err button').click()`)
  await waitFor(`!document.querySelector('.new-agent-search-err')`, 'list retry succeeded (New #11)')
  // Now release the in-flight body search -> it MUST land and clear bodyBusy!
  await setState({ release: 'body' })
  await waitFor(`document.querySelector('.hist-day-body')?.textContent?.includes('2') && document.querySelectorAll('.hist-row').length >= 2`, 'in-flight body hits landed after list retry (New #11)')
  assert.equal(
    await evalJson(`document.querySelector('.hist-day-body .hist-lnk')?.textContent?.includes('停止') || false`),
    false,
    'Round 3 New #11 failed: bodyBusy remained stuck after list retry',
  )

  // Round 4 #9: Filter change + list failure must NOT keep previous filter's items/cursor,
  // and valid body hits for the new filter must remain selectable and launchable!
  await setInputValue('.hist-search input', 'OpenCode')
  await waitFor(`document.querySelectorAll('.hist-row').length === 1 && document.querySelector('.hist-row')?.textContent?.includes('OpenCode')`, 'filter A (OpenCode) loaded (#9)')
  await setState({ clearRequests: true, failNextList: true })
  await setInputValue('.hist-search input', 'PRAGMA_R4_9')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.new-agent-search-err')) && document.querySelector('.hist-day-body')?.textContent?.includes('2') && document.querySelectorAll('.hist-row').length >= 2`, 'filter B list failed while body hits succeeded (#9)')
  const r4n9State = await evalJson(`({
    metaHdr: document.querySelector('.hist-day:not(.hist-day-body)')?.textContent || '',
    rows: [...document.querySelectorAll('.hist-row')].map((r) => r.textContent || ''),
    submitDisabled: Boolean(document.querySelector('.hist-foot-acts button[type="submit"]')?.disabled),
    hasContinue: Boolean(document.querySelector('.hist-foot-info .hist-lnk')),
  })`)
  assert.ok(r4n9State.metaHdr.includes('0'), `Round 4 #9 failed: summary count must be 0 after failed filter-B list, got ${r4n9State.metaHdr}`)
  assert.ok(!r4n9State.rows.some((t) => t.includes('OpenCode')), `Round 4 #9 failed: stale filter-A row leaked into failed filter-B: ${JSON.stringify(r4n9State.rows)}`)
  assert.equal(r4n9State.submitDisabled, false, 'Round 4 #9 failed: valid body hit must be launchable even when list failed')
  if (r4n9State.hasContinue) {
    await setState({ clearRequests: true })
    await waitFor(`document.querySelector('.hist-foot-info .hist-lnk')`, 'search settled, with its continue button')
    await evalJson(`document.querySelector('.hist-foot-info .hist-lnk').click()`)
    await pollDelay(120)
    const badListCursor = (await getRequests()).some((r) => r.kind === 'list' && r.cursor === 'page2')
    assert.equal(badListCursor, false, 'Round 4 #9 failed: Continue sent stale filter-A list cursor under filter-B')
  }

  // Round 4 #10: Body source warning -> clicking Reload in search mode must reload BOTH list AND body search!
  await setState({ clearRequests: true, bodyWarnEmpty: true })
  await setInputValue('.hist-search input', 'PRAGMA_R4_10')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`Boolean(document.querySelector('.hist-warn-reload'))`, 'body warning banner rendered (#10)')
  await setState({ clearRequests: true, bodyWarnEmpty: false })
  await evalJson(`document.querySelector('.hist-warn-reload').click()`)
  await waitFor(`!document.querySelector('.hist-warn') && document.querySelector('.hist-day-body')?.textContent?.includes('2') && document.querySelectorAll('.hist-row').length >= 2`, 'Reload in search mode re-ran body search and showed real hits (#10)')
  const r4n10Reqs = await getRequests()
  assert.ok(r4n10Reqs.some((r) => r.kind === 'list' && !r.cursor), 'Round 4 #10 failed: Reload did not reload list')
  assert.ok(r4n10Reqs.some((r) => r.kind === 'body-search' && !r.cursor), 'Round 4 #10 failed: Reload did not reload body search')

  // Round 4 #11: Filter change aborts in-flight preview, same item remains selected -> preview MUST re-fetch!
  await openHistory({ lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
  await setState({ clearRequests: true, holdPreviewId: 'agy-hist-005' })
  await setInputValue('.hist-search input', 'Antigravity')
  await waitFor(`document.querySelectorAll('.hist-row').length === 1 && document.querySelector('.hist-pv-title')?.textContent?.includes('Antigravity')`, 'agy-hist-005 selected with preview held (#11)')
  await pollDelay(80)
  // Change search filter while preview #1 is still in flight; new result still has only agy-hist-005!
  await setInputValue('.hist-search input', '13 GB')
  await setState({ release: 'preview' })
  await waitFor(`document.querySelectorAll('.hist-pv-msgs .hist-pv-u, .hist-pv-msgs .hist-pv-a').length >= 3 && document.querySelector('.hist-pv-msgs')?.textContent?.includes('桌面端双栏')`, 'Round 4 #11 failed: preview stayed blank after filter change aborted in-flight preview')
  const r4n11PrevReqs = (await getRequests()).filter((r) => r.kind === 'preview' && r.id === 'agy-hist-005')
  assert.ok(r4n11PrevReqs.length >= 2, `Round 4 #11 failed: expected >= 2 preview requests for agy-hist-005, got ${r4n11PrevReqs.length}`)

  // Restore PRAGMA query for remaining #8 / #1 checks
  await setInputValue('.hist-search input', 'PRAGMA')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`document.querySelectorAll('.hist-mark').length >= 2`, 'PRAGMA body hits ready')

  // Finding #8: Stop in-flight body search -> shows stopped status + retry button, NEVER "没有匹配" or "已查全部"
  await setState({ clearRequests: true, delayNextBodyMs: 2500 })
  await waitFor(`document.querySelector('.hist-foot-info .hist-lnk')`, 'search settled, with its continue button')
  await evalJson(`document.querySelector('.hist-foot-info .hist-lnk').click()`)
  await waitFor(`document.querySelector('.hist-day-body .hist-lnk')?.textContent?.includes('停止')`, 'in-flight body search active')
  await evalJson(`document.querySelector('.hist-day-body .hist-lnk').click()`)
  await waitFor(`document.querySelector('.hist-status')?.textContent?.includes('已停止')`, 'stopped body search notice shown (#8)')
  const stoppedState = await evalJson(`({
    listText: document.querySelector('.hist-list')?.textContent || '',
    footText: document.querySelector('.hist-foot-info')?.textContent || '',
    retryBtn: document.querySelector('.hist-body-cta')?.textContent?.trim() || '',
  })`)
  assert.ok(!stoppedState.listText.includes('没有匹配'), `stopped search must NOT show noMatch (#8): ${stoppedState.listText}`)
  assert.ok(!stoppedState.footText.includes('全部'), `stopped search must NOT show checkedAll (#8): ${stoppedState.footText}`)
  assert.ok(stoppedState.retryBtn.includes('重新查找'), `stopped search must offer retry CTA (#8): ${stoppedState.retryBtn}`)
  assert.equal(
    await evalJson(`[...document.querySelectorAll('.hist-list button')].filter((b) => b.textContent.includes('重新查找')).length`),
    1,
    'after a stop: one way to search again',
  )
  assert.ok((await getRequests()).some((r) => r.kind === 'body-cancel'), 'Stop button must notify host cancel endpoint')

  // Finding #8 (error case): failed body search -> shows error + retry, NEVER "没有匹配" or "已查全部"
  await setState({ failNextBody: true })
  await evalJson(`document.querySelector('.hist-body-cta').click()`)
  await waitFor(`Boolean(document.querySelector('.hist-status.err'))`, 'body search error rendered (#8)')
  const errState = await evalJson(`({
    listText: document.querySelector('.hist-list')?.textContent || '',
    footText: document.querySelector('.hist-foot-info')?.textContent || '',
    retryBtn: document.querySelector('.hist-body-cta')?.textContent?.trim() || '',
  })`)
  assert.ok(!errState.listText.includes('没有匹配'), `errored search must NOT show noMatch (#8)`)
  assert.ok(!errState.footText.includes('全部'), `errored search must NOT show checkedAll (#8)`)
  assert.ok(errState.retryBtn.includes('重新查找'), `errored search must offer retry CTA (#8)`)

  // Finding #1: focus search box, then click dedicated body CTA button (blur on pointerdown) -> runs body search, ZERO launches
  await setState({ clearRequests: true })
  await evalJson(`document.querySelector('.hist-search input').focus()`)
  await evalJson(`document.querySelector('.hist-body-cta').dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))`)
  await evalJson(`document.querySelector('.hist-body-cta').click()`)
  await waitFor(`document.querySelectorAll('.hist-mark').length >= 2`, 'body CTA retry succeeded (#1/#8)')
  assert.equal((await getRequests()).filter((r) => r.kind === 'start-agent').length, 0, 'clicking body CTA must NEVER launch agent (#1)')

  // Changing search query while a body search is in-flight cancels the remote process
  await setState({ clearRequests: true, delayNextBodyMs: 2500 })
  await waitFor(`document.querySelector('.hist-foot-info .hist-lnk')`, 'search settled, with its continue button')
  await evalJson(`document.querySelector('.hist-foot-info .hist-lnk').click()`)
  await waitFor(`document.querySelector('.hist-day-body .hist-lnk')?.textContent?.includes('停止')`, 'in-flight body search active')
  await setInputValue('.hist-search input', 'PRAGMA2')
  await pollDelay(120)
  assert.ok((await getRequests()).some((r) => r.kind === 'body-cancel'), 'changing query during in-flight body search must call body-search cancel')

  // Finding #7: aborting an in-flight loadMore via filter change resets loadingMore cleanly
  await setInputValue('.hist-search input', '')
  await waitFor(`Boolean(document.querySelector('.hist-more-btn'))`, 'load more button back after clearing search')
  await setState({ holdMore: true })
  await evalJson(`document.querySelector('.hist-more-btn').click()`)
  await waitFor(`document.querySelector('.hist-more-btn')?.disabled === true`, 'loadMore in flight')
  // Change filter mid-flight, then clear it
  await setInputValue('.hist-search input', 'sqlite')
  await pollDelay(60)
  await setInputValue('.hist-search input', '')
  await setState({ release: 'more' })
  await waitFor(`document.querySelector('.hist-more-btn')?.disabled === false`, 'loadingMore reset after epoch change (#7)')
  await evalJson(`document.querySelector('.hist-more-btn').click()`)
  await waitFor(`document.querySelectorAll('.hist-row').length === 6`, 'subsequent loadMore succeeds (#7)')

  // Finding #3: stale auto response from session A must NEVER leak into session B
  await setState({ holdAuto: true })
  await evalJson(`document.querySelector('.hist-auto-btn').click()`)
  await pollDelay(60)
  // Switch target session to sess-h1-tmux while sess-h1-main's auto request is still in-flight
  await evalJson(`document.querySelector('.hist-target-btn').click()`)
  await waitFor(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length >= 2`, 'target menu open for #3')
  await evalJson(`document.querySelectorAll('[role="menu"] [role="menuitem"]')[1].click()`)
  await waitFor(`document.querySelector('.hist-foot-target')?.textContent?.includes('ops')`, 'switched to ops session (#3)')
  // Release sess-h1-main's stale auto response now
  await setState({ release: 'auto' })
  await pollDelay(120)
  await evalJson(`document.querySelector('.hist-auto-btn').click()`)
  await waitFor(`document.querySelectorAll('.hist-auto-list .hist-row').length === 1`, 'sess-h1-tmux auto list loaded (#3)')
  const autoTextSess2 = await evalJson(`document.querySelector('.hist-auto-list')?.textContent || ''`)
  assert.ok(autoTextSess2.includes('ops session auto script #999'), `expected sess2 auto item: ${autoTextSess2}`)
  assert.ok(!autoTextSess2.includes('nightly ci triage'), `stale sess1 auto item leaked into sess2 (#3): ${autoTextSess2}`)

  // Finding #2: focusing row 2 (Codex) syncs selection & Enter launches row 2 (codex-hist-002), NOT row 1!
  await setState({ clearRequests: true })
  await evalJson(`document.querySelectorAll('.hist-row')[1].focus()`)
  await waitFor(`document.querySelector('.hist-pv-title')?.textContent?.includes('state_5.sqlite')`, 'focusing row 2 synced selection (#2)')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Enter on focused row 2 launched and closed dialog (#2)')
  const launchedReqs = (await getRequests()).filter((r) => r.kind === 'start-agent')
  assert.equal(launchedReqs.length, 1, 'expected exactly one launch (#2)')
  assert.equal(launchedReqs[0].body.resume, 'codex-hist-002', `Enter must launch focused row 2 (#2), got ${launchedReqs[0].body.resume}`)
  assert.equal(launchedReqs[0].body.kind, 'codex', `expected codex kind (#2), got ${launchedReqs[0].body.kind}`)

  // Finding #18 (confirm launch): reopen, click Continue on OpenCode maybe-running -> confirm "仍然继续" -> launches!
  await openHistory({ lang: 'zh-CN', theme: 'light', width: 1440, height: 900, mobile: false })
  await setState({ clearRequests: true })
  await evalJson(`document.querySelectorAll('.hist-row')[2].click()`)
  await waitFor(`document.querySelector('.hist-pv-title')?.textContent?.includes('OpenCode')`, 'OpenCode selected for confirm')
  await evalJson(`document.querySelector('.hist-foot-acts button[type="submit"]').click()`)
  await waitFor(`Boolean(document.querySelector('.hist-maybe-confirm'))`, 'inline maybe-running confirm shown')
  await evalJson(`[...document.querySelectorAll('.hist-maybe-confirm-acts button')].find((b) => b.textContent.includes('仍然继续')).click()`)
  await waitFor(`!document.querySelector('.new-agent-dialog, .new-agent-draft-pane')`, 'Continue anyway launched OpenCode (#18)')
  const ocReqs = (await getRequests()).filter((r) => r.kind === 'start-agent')
  assert.equal(ocReqs.length, 1, 'expected 1 OpenCode launch after confirming (#18)')
  assert.equal(ocReqs[0].body.resume, 'opencode-ambig-003')

  // =========================================================================
  // 2. Desktop Dark + Warnings Banner + Agent Dropdown open (1440x900, zh-CN, dark)
  // =========================================================================
  await openHistory({ lang: 'zh-CN', theme: 'dark', width: 1440, height: 900, mobile: false, warningsMode: 'missing_tools' })
  await waitFor(`Boolean(document.querySelector('.hist-warn'))`, 'missing tools warnings banner rendered')
  const warnText = await evalJson(`document.querySelector('.hist-warn')?.textContent?.trim()`)
  assert.ok(warnText.includes('Codex') && warnText.includes('OpenCode'), `warnings must name skipped agents: ${warnText}`)
  assert.equal(await evalJson(`Boolean(document.querySelector('.hist-warn-reload'))`), true, 'warnings banner must include Reload button (II.2)')
  await checkGeometry('1440-zh-dark-list', { width: 1440, mobile: false, inPreview: true })
  await shot('1440-zh-dark-list')
  // Round 3 II.2: clicking Reload on warning banner restarts from page 1 and clears warnings once recovered
  await setState({ warningsMode: 'none', clearRequests: true })
  await evalJson(`document.querySelector('.hist-warn-reload').click()`)
  await waitFor(`!document.querySelector('.hist-warn')`, 'warnings Reload button reloaded from page 1 (II.2)')
  assert.ok((await getRequests()).some((r) => r.kind === 'list' && !r.cursor), 'Reload button must request page 1 without cursor')

  // Round 3 Section IV: preview with tail_only_tools shows notice while keeping opening message
  await setState({ tailOnlyToolsId: 'agy-hist-005' })
  await evalJson(`document.querySelectorAll('.hist-row')[4].click()`)
  await waitFor(`document.querySelector('.hist-pv-msgs')?.textContent?.includes('工具操作')`, 'tail_only_tools notice rendered in preview (IV)')
  assert.ok(
    await evalJson(`document.querySelector('.hist-pv-msgs')?.textContent?.includes('13 GB')`),
    'opening message must remain visible alongside tail_only_tools notice (IV)',
  )
  await setState({ tailOnlyToolsId: '' })

  // Open Agent dropdown, verify 5 agents + icons + no pi + dark popover fg != bg
  await evalJson(`document.querySelectorAll('.hist-dd')[0].click()`)
  await waitFor(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length === 6`, 'All + 5 agents in dropdown')
  const dropInfo = await evalJson(`(() => {
    const pop = document.querySelector('[role="menu"]');
    const cs = getComputedStyle(pop);
    const items = [...pop.querySelectorAll('[role="menuitem"]')];
    return {
      fg: cs.color,
      bg: cs.backgroundColor,
      names: items.map((e) => e.textContent.trim().toLowerCase()),
      svgCount: pop.querySelectorAll('svg').length,
    };
  })()`)
  assert.notEqual(dropInfo.fg, dropInfo.bg, 'popover fg and bg must differ in dark mode')
  assert.ok(!dropInfo.names.includes('pi'), 'pi must not appear in agent dropdown')
  assert.ok(dropInfo.svgCount >= 5, `agent dropdown must render icons for all 5 agents, got ${dropInfo.svgCount}`)
  await shot('1440-zh-dark-dropdown')

  // =========================================================================
  // 3. Desktop English Light & Dark (1440x900)
  // =========================================================================
  await openHistory({ lang: 'en', theme: 'light', width: 1440, height: 900, mobile: false })
  await checkGeometry('1440-en-light-list', { width: 1440, mobile: false, inPreview: true })
  await shot('1440-en-light-list')

  await openHistory({ lang: 'en', theme: 'dark', width: 1440, height: 900, mobile: false })
  await checkGeometry('1440-en-dark-list', { width: 1440, mobile: false, inPreview: true })
  await shot('1440-en-dark-list')

  // =========================================================================
  // 4. Tablet 820x1024 (single column + in-dialog preview + Esc return preserving state)
  // =========================================================================
  await openHistory({ lang: 'zh-CN', theme: 'light', width: 820, height: 1024, mobile: false })
  await checkGeometry('820-zh-light-list', { width: 820, mobile: false, inPreview: false })
  await shot('820-zh-light-list')

  // Type filter, click item -> enters preview page; Esc returns to list preserving query!
  await setInputValue('.hist-search input', 'sqlite')
  await waitFor(`document.querySelectorAll('.hist-row').length >= 1`, 'filtered row on 820')
  await evalJson(`document.querySelector('.hist-row').click()`)
  await waitFor(`Boolean(document.querySelector('.hist-pv') && document.querySelector('.hist-back'))`, 'narrow preview page opened')
  await checkGeometry('820-zh-light-preview', { width: 820, mobile: false, inPreview: true })
  await dispatchKey({ key: 'Escape', code: 'Escape', keyCode: 27 })
  await waitFor(`!document.querySelector('.hist-back') && Boolean(document.querySelector('.hist-list'))`, 'Esc returned to list from preview')
  assert.equal(await evalJson(`document.querySelector('.hist-search input').value`), 'sqlite', 'search query preserved on return from preview')

  await openHistory({ lang: 'zh-CN', theme: 'dark', width: 820, height: 1024, mobile: false })
  // Check E19 at 820px: body hit <mark> inside .hist-row-t2 is completely visible
  await setInputValue('.hist-search input', 'PRAGMA')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`document.querySelectorAll('.hist-mark').length >= 2`, '820 body hits rendered')
  await checkMarkVisible('820px')
  await shot('820-zh-dark-search')
  await setInputValue('.hist-search input', '')
  await waitFor(`document.querySelectorAll('.hist-row').length >= 5`, '820 list restored')
  await evalJson(`document.querySelectorAll('.hist-row')[1].click()`)
  await waitFor(`Boolean(document.querySelector('.hist-pv') && document.querySelector('.hist-back'))`, '820 dark preview')
  await checkGeometry('820-zh-dark-preview', { width: 820, mobile: false, inPreview: true })
  await shot('820-zh-dark-preview')
  // Finding #22: switching target session on narrow preview returns to list view (not empty preview)
  await evalJson(`document.querySelector('.hist-target-btn').click()`)
  await waitFor(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length >= 2`, '820 target menu open')
  await evalJson(`(() => {
    const cur = document.querySelector('.hist-target-btn')?.textContent || '';
    const items = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    const other = items.find((m) => cur.includes('ops') ? !m.textContent.includes('ops') : m.textContent.includes('ops'));
    if (!other) throw new Error('missing alternate target session');
    other.click();
  })()`)
  await waitFor(`!document.querySelector('.hist-back') && document.querySelectorAll('.hist-row').length >= 5`, 'switching target on 820 preview returned to list (#22)')

  await openHistory({ lang: 'en', theme: 'light', width: 820, height: 1024, mobile: false })
  await checkGeometry('820-en-light-list', { width: 820, mobile: false, inPreview: false })
  await shot('820-en-light-list')

  await openHistory({ lang: 'en', theme: 'dark', width: 820, height: 1024, mobile: false })
  await evalJson(`document.querySelectorAll('.hist-row')[1].click()`)
  await waitFor(`Boolean(document.querySelector('.hist-pv') && document.querySelector('.hist-back'))`, '820 en dark preview')
  await checkGeometry('820-en-dark-preview', { width: 820, mobile: false, inPreview: true })
  await shot('820-en-dark-preview')

  // =========================================================================
  // 5. Phone 390x844 (bottom sheet + >= 44px touch targets)
  // =========================================================================
  await openHistory({ lang: 'zh-CN', theme: 'light', width: 390, height: 844, mobile: true })
  await checkGeometry('390-zh-light-list', { width: 390, mobile: true, inPreview: false })
  await shot('390-zh-light-list')

  // Check E19 & Task A at 390px: first-message hit & body hit <mark> inside .hist-row-t2 stay completely visible
  await setInputValue('.hist-search input', 'sdk-cli')
  await waitFor(`document.querySelector('.hist-row .hist-row-t2 .hist-mark')?.textContent === 'sdk-cli'`, '390 zh first-message hit rendered')
  assert.equal(await evalJson(`document.querySelector('.hist-row .hist-row-k-first')?.textContent || ''`), '开头：')
  await checkMarkVisible('390px-zh-first-hit')

  await setInputValue('.hist-search input', 'PRAGMA')
  await dispatchKey({ key: 'Enter', code: 'Enter', keyCode: 13 })
  await waitFor(`document.querySelectorAll('.hist-mark').length >= 2`, '390 body hits rendered')
  await checkMarkVisible('390px')
  // Round 3 Item 5 at 390px: long title hit centered and visible, full title in tooltip & sr-only
  const title390 = await evalJson(`(() => {
    const tt = [...document.querySelectorAll('.hist-row .hist-row-tt')].find((el) => el.querySelector('.hist-mark'));
    if (!tt) return { ok: false, reason: 'no highlighted title' };
    const tr = tt.getBoundingClientRect();
    const mr = tt.querySelector('.hist-mark').getBoundingClientRect();
    const fullTitle = tt.getAttribute('title') || '';
    const srText = tt.querySelector('.sr-only')?.textContent || '';
    return {
      ok: mr.width > 0 && mr.left >= tr.left - 1 && mr.right <= tr.right + 1,
      fullTitle,
      srText,
      mr: [Math.round(mr.left), Math.round(mr.right)],
      tr: [Math.round(tr.left), Math.round(tr.right)],
    };
  })()`)
  assert.equal(title390.ok, true, `390px long title hit must be visible (Item 5): ${JSON.stringify(title390)}`)
  assert.ok(title390.fullTitle.includes('PRAGMA'), `390px title tooltip must contain full title: ${JSON.stringify(title390)}`)
  assert.equal(title390.srText, title390.fullTitle, `390px cropped title must preserve full title in sr-only: ${JSON.stringify(title390)}`)

  // Round 3 Item 6 at 390px: simultaneous parent-dir + repo hit keeps BOTH marks visible inside .hist-row-t3
  await setInputValue('.hist-search input', 'corral-wt monorepo')
  await waitFor(`document.querySelectorAll('.hist-row .hist-row-t3 .hist-mark').length >= 2`, '390 dual dir+repo marks rendered')
  const dualDir390 = await evalJson(`(() => {
    const t3 = document.querySelector('.hist-row .hist-row-t3');
    if (!t3) return { ok: false, reason: 'missing t3' };
    const pr = t3.getBoundingClientRect();
    const marks = [...t3.querySelectorAll('.hist-mark')];
    const texts = marks.map((m) => m.textContent);
    const clipped = marks.filter((m) => {
      const r = m.getBoundingClientRect();
      return r.width <= 0 || r.left < pr.left - 1 || r.right > pr.right + 1;
    }).map((m) => m.textContent);
    return { ok: marks.length >= 2 && clipped.length === 0, texts, clipped };
  })()`)
  assert.equal(dualDir390.ok, true, `390px dual parent+repo dir hit must keep both marks visible (Item 6): ${JSON.stringify(dualDir390)}`)

  await shot('390-zh-light-search')
  await setInputValue('.hist-search input', '')
  await waitFor(`document.querySelectorAll('.hist-row').length >= 5`, '390 list restored')

  await evalJson(`document.querySelectorAll('.hist-row')[1].click()`)
  await waitFor(`Boolean(document.querySelector('.hist-pv') && document.querySelector('.hist-back'))`, '390 zh light preview')
  await checkGeometry('390-zh-light-preview', { width: 390, mobile: true, inPreview: true })
  await shot('390-zh-light-preview')
  // Finding #22 on 390px phone preview as well
  await evalJson(`document.querySelector('.hist-target-btn').click()`)
  await waitFor(`document.querySelectorAll('[role="menu"] [role="menuitem"]').length >= 2`, '390 target menu open')
  await evalJson(`(() => {
    const cur = document.querySelector('.hist-target-btn')?.textContent || '';
    const items = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')];
    const other = items.find((m) => cur.includes('ops') ? !m.textContent.includes('ops') : m.textContent.includes('ops'));
    if (!other) throw new Error('missing alternate target session');
    other.click();
  })()`)
  await waitFor(`!document.querySelector('.hist-back') && document.querySelectorAll('.hist-row').length >= 5`, 'switching target on 390 preview returned to list (#22)')

  await openHistory({ lang: 'zh-CN', theme: 'dark', width: 390, height: 844, mobile: true })
  await checkGeometry('390-zh-dark-list', { width: 390, mobile: true, inPreview: false })
  await shot('390-zh-dark-list')

  await openHistory({ lang: 'en', theme: 'light', width: 390, height: 844, mobile: true })
  await checkGeometry('390-en-light-list', { width: 390, mobile: true, inPreview: false })
  await shot('390-en-light-list')
  await setInputValue('.hist-search input', 'sdk-cli')
  await waitFor(`document.querySelector('.hist-row .hist-row-t2 .hist-mark')?.textContent === 'sdk-cli'`, '390 en first-message hit rendered')
  assert.equal(await evalJson(`document.querySelector('.hist-row .hist-row-k-first')?.textContent || ''`), 'First: ')
  await checkMarkVisible('390px-en-first-hit')

  await openHistory({ lang: 'en', theme: 'dark', width: 390, height: 844, mobile: true })
  await evalJson(`document.querySelectorAll('.hist-row')[1].click()`)
  await waitFor(`Boolean(document.querySelector('.hist-pv') && document.querySelector('.hist-back'))`, '390 en dark preview')
  await checkGeometry('390-en-dark-preview', { width: 390, mobile: true, inPreview: true })
  await shot('390-en-dark-preview')

  assert.deepEqual(pageTrouble, [], `unexpected page exceptions: ${JSON.stringify(pageTrouble)}`)
  console.log('history dialog Chromium E2E & geometry matrix (390/820/1440 x zh/en x light/dark): all checks passed')
} finally {
  if (closeBrowserViaCDP) {
    try {
      await closeBrowserViaCDP()
    } catch {}
  }
  if (ws) {
    try {
      ws.close()
    } catch {}
  }
  await closeHttpServer(server)
  await stopProcessGroup(proc)
  removeTempDir(chromeUserDataDir)
}
