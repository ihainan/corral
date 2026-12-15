// Tests for Item D: Unified tool-name -> verb table shared by the running
// status bar, its expanded detail title, and step group rows across all 5
// supported agents (Claude Code, Codex, Devin, OpenCode, Antigravity) in both
// zh-CN and en.

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import crypto from 'node:crypto'
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import http from 'node:http'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const rootDir = fileURLToPath(new URL('..', import.meta.url))
const distDir = path.join(rootDir, 'dist')

function readSrc(rel) {
  return readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
}

function loadTs(relPath, stubs = {}) {
  let out = ts.transpileModule(readSrc(relPath), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  for (const [spec, url] of Object.entries(stubs)) {
    out = out.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  return `data:text/javascript;base64,${Buffer.from(out).toString('base64')}`
}

async function runUnitTests() {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
  globalThis.document = { documentElement: { lang: 'zh-CN' } }
  globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }

  const storageStub = 'data:text/javascript,export const local = { get: () => null, set: () => {}, del: () => {} }'
  const i18nUrl = loadTs('../src/i18n.ts', { './storage': storageStub })
  const rewindUrl = loadTs('../src/terminal/rewindFiles.ts')
  const shellCardUrl = loadTs('../src/terminal/shellCard.ts')
  const activeStepUrl = loadTs('../src/terminal/activeStep.ts')
  const convoItemsUrl = loadTs('../src/terminal/convoItems.ts', {
    '../i18n': i18nUrl,
    './rewindFiles': rewindUrl,
    './shellCard': shellCardUrl,
    './activeStep': activeStepUrl,
  })
  const runningBarUrl = loadTs('../src/terminal/runningStatusBar.ts', {
    './activeStep': activeStepUrl,
  })

  const i18n = await import(i18nUrl)
  const convoItems = await import(convoItemsUrl)
  const runningBar = await import(runningBarUrl)

  assert.equal(typeof convoItems.TOOL_VERB_MAP, 'object', 'convoItems must export shared TOOL_VERB_MAP')
  assert.equal(typeof convoItems.VERB_SAID, 'object', 'convoItems must export shared VERB_SAID')
  assert.equal(typeof convoItems.toolVerbLabel, 'function', 'convoItems must export shared toolVerbLabel')

  // Verify Conversation.tsx wires RunningStatusBar AND ToolRow through the shared toolVerbLabel.
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(
    convoSrc,
    /RunningStatusBar[\s\S]*?toolDisplayName:\s*\(name,\s*tool\)\s*=>[\s\S]*?toolVerbLabel\(name\)/,
    'RunningStatusBar must use shared toolVerbLabel instead of raw toolName',
  )
  assert.match(
    convoSrc,
    /convo-step-verb['"]\}>\{tool\.stdin \? stdinSaid\(tool\.stdin\)\.verb : toolVerbLabel\(tool\.name\)\}/,
    'ToolRow must use the same shared toolVerbLabel',
  )

  // Exhaustive matrix across Claude Code, Codex, Devin, OpenCode, and Antigravity.
  const EXPECTED = [
    // Claude Code
    ['Bash', '运行', 'Ran'],
    ['BashOutput', '运行', 'Ran'],
    ['Read', '读取', 'Read'],
    ['LS', '读取', 'Read'],
    ['Edit', '修改', 'Edited'],
    ['MultiEdit', '修改', 'Edited'],
    ['NotebookEdit', '修改', 'Edited'],
    ['Write', '写入', 'Wrote'],
    ['Grep', '搜索', 'Searched'],
    ['Glob', '搜索', 'Searched'],
    ['WebSearch', '搜索', 'Searched'],
    ['ToolSearch', '搜索', 'Searched'],
    ['WebFetch', '打开', 'Fetched'],
    ['Agent', '子智能体', 'Subagent'],
    ['Task', '子智能体', 'Subagent'],
    ['TaskCreate', '任务', 'Task'],
    ['TaskUpdate', '任务', 'Task'],
    ['TaskList', '任务', 'Task'],
    ['TaskGet', '任务', 'Task'],
    ['TodoWrite', '任务', 'Task'],
    ['TodoRead', '任务', 'Task'],
    ['AskUserQuestion', '提问', 'Asked'],
    ['ExitPlanMode', '提出计划', 'Proposed a plan'],
    ['Monitor', '等待', 'Waited for'],
    ['Sleep', '等待', 'Waited for'],
    ['TaskStop', '停止', 'Stopped'],
    ['KillShell', '停止', 'Stopped'],
    ['Artifact', '页面', 'Artifact'],
    ['ArtifactData', '页面', 'Artifact'],
    ['SendMessage', '发消息', 'Sent to'],
    ['Skill', '技能', 'Skill'],
    ['ListAgents', '智能体列表', 'Agents'],
    ['CronCreate', '定时', 'Scheduled'],
    ['CronDelete', '定时', 'Scheduled'],
    ['CronList', '定时', 'Scheduled'],
    ['ScheduleWakeup', '定时', 'Scheduled'],
    ['advisor', '问顾问', 'Asked the advisor'],

    // Codex
    ['exec_command', '运行', 'Ran'],
    ['shell_command', '运行', 'Ran'],
    ['shell', '运行', 'Ran'],
    ['local_shell', '运行', 'Ran'],
    ['container.exec', '运行', 'Ran'],
    ['write_stdin', '运行', 'Ran'],
    ['apply_patch', '修改', 'Edited'],
    ['patch', '修改', 'Edited'],
    ['view_image', '读取', 'Read'],
    ['web__run', '搜索', 'Searched'],
    ['web_run', '搜索', 'Searched'],
    ['update_plan', '任务', 'Task'],
    ['request_user_input', '提问', 'Asked'],
    ['request_user_input_async', '提问', 'Asked'],
    ['create_goal', '目标', 'Goal'],
    ['update_goal', '目标', 'Goal'],
    ['get_goal', '目标', 'Goal'],
    ['sleep', '等待', 'Waited for'],
    ['wait', '等待', 'Waited for'],
    ['wait_agent', '等待', 'Waited for'],
    ['spawn_agent', '子智能体', 'Subagent'],
    ['send_message', '发消息', 'Sent to'],
    ['send_input', '发消息', 'Sent to'],
    ['list_agents', '智能体列表', 'Agents'],
    ['close_agent', '停止', 'Stopped'],

    // Devin
    ['exec', '运行', 'Ran'],
    ['read', '读取', 'Read'],
    ['edit', '修改', 'Edited'],
    ['write', '写入', 'Wrote'],
    ['grep', '搜索', 'Searched'],
    ['find_file_by_name', '搜索', 'Searched'],
    ['web_search', '搜索', 'Searched'],
    ['todo_write', '任务', 'Task'],
    ['get_output', '运行', 'Ran'],
    ['kill_shell', '停止', 'Stopped'],

    // OpenCode
    ['bash', '运行', 'Ran'],
    ['multiedit', '修改', 'Edited'],
    ['glob', '搜索', 'Searched'],
    ['list', '读取', 'Read'],
    ['webfetch', '打开', 'Fetched'],
    ['websearch', '搜索', 'Searched'],
    ['codesearch', '搜索', 'Searched'],
    ['task', '子智能体', 'Subagent'],
    ['todowrite', '任务', 'Task'],
    ['todoread', '任务', 'Task'],
    ['skill', '技能', 'Skill'],
    ['question', '提问', 'Asked'],
    ['subagent', '子智能体', 'Subagent'],

    // Antigravity
    ['run_command', '运行', 'Ran'],
    ['read_file', '读取', 'Read'],
    ['write_file', '写入', 'Wrote'],
    ['edit_file', '修改', 'Edited'],
    ['replace_file_content', '修改', 'Edited'],
    ['multi_replace_file_content', '修改', 'Edited'],
    ['grep_search', '搜索', 'Searched'],
    ['find_by_name', '搜索', 'Searched'],
    ['list_dir', '读取', 'Read'],
    ['search_web', '搜索', 'Searched'],
    ['read_url_content', '打开', 'Fetched'],
    ['web_fetch', '打开', 'Fetched'],
    ['ask_question', '提问', 'Asked'],
    ['invoke_subagent', '子智能体', 'Subagent'],
    ['schedule', '定时', 'Scheduled'],

    // MCP
    ['mcp__playwright__browser_click', '浏览器', 'Browser'],
    ['mcp__notion__get_page', '文档', 'Document'],
    ['mcp__github__list_issues', '工具', 'Called'],

    // Unknown -> raw tool name unchanged
    ['CustomBuildTool', 'CustomBuildTool', 'CustomBuildTool'],
    ['my_unknown_tool', 'my_unknown_tool', 'my_unknown_tool'],
  ]

  for (const [lang, col] of [['zh-CN', 1], ['en', 2]]) {
    i18n.setLang(lang)
    for (const row of EXPECTED) {
      const name = row[0]
      const want = row[col]
      assert.equal(convoItems.toolVerbLabel(name), want, `${lang}: toolVerbLabel(${name})`)

      const part = { kind: 'tool', tool: { id: 't1', name, detail: '/repo/a/b/c/file.ts', done: false } }
      const bar = runningBar.resolveRunningBarInfo({
        list: [{ kind: 'work', key: 'w1', steps: [part], live: true, moving: true, busy: part }],
        thinkingLabel: 'Thinking',
        workingLabel: 'Working',
        toolDisplayName: convoItems.toolVerbLabel,
        thoughtTitleOf: (s) => s,
        partTimeOf: () => undefined,
      })
      assert.equal(bar.toolLabel, want, `${lang}: runbar toolLabel for ${name} must match group verb`)
    }
  }

  // Raw file & command tools also get clean path shortening and leading-cd stripping in running bar.
  i18n.setLang('zh-CN')
  const agyEdit = { kind: 'tool', tool: { id: 'e1', name: 'edit_file', detail: '/home/dev/project/internal/convo/agy.go', done: false } }
  const agyEditInfo = runningBar.resolveRunningBarInfo({
    list: [{ kind: 'work', key: 'w1', steps: [agyEdit], live: true, moving: true, busy: agyEdit }],
    thinkingLabel: '思考中',
    workingLabel: '工作中',
    toolDisplayName: convoItems.toolVerbLabel,
    thoughtTitleOf: (s) => s,
    partTimeOf: () => undefined,
  })
  assert.equal(agyEditInfo.toolLabel, '修改')
  assert.equal(agyEditInfo.desc, '…/internal/convo/agy.go')
  assert.equal(agyEditInfo.fullText, '/home/dev/project/internal/convo/agy.go')

  const agyCmd = { kind: 'tool', tool: { id: 'c1', name: 'run_command', detail: 'cd /home/dev/project && go test ./...', done: false } }
  const agyCmdInfo = runningBar.resolveRunningBarInfo({
    list: [{ kind: 'work', key: 'w2', steps: [agyCmd], live: true, moving: true, busy: agyCmd }],
    thinkingLabel: '思考中',
    workingLabel: '工作中',
    toolDisplayName: convoItems.toolVerbLabel,
    thoughtTitleOf: (s) => s,
    partTimeOf: () => undefined,
  })
  assert.equal(agyCmdInfo.toolLabel, '运行')
  assert.equal(agyCmdInfo.desc, 'go test ./...')
  assert.equal(agyCmdInfo.fullText, 'cd /home/dev/project && go test ./...')

  console.log(`runbar-tool-verbs unit tests: all ${EXPECTED.length} tool mappings x 2 languages passed`)
}

function findChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = path.join(os.homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(path.join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch { /* ignore */ }
  }
  return candidates.find((p) => existsSync(p)) || null
}

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.woff': 'font/woff',
  '.json': 'application/json',
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms))
}

async function waitFor(label, fn, timeoutMs = 5000) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    const v = await fn()
    if (v) return v
    await sleep(30)
  }
  throw new Error(`Timed out waiting for ${label}`)
}

function openCdpSocket(wsUrl) {
  const u = new URL(wsUrl)
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64')
    const socket = net.connect(Number(u.port), u.hostname)
    let handshakeDone = false
    let buf = Buffer.alloc(0)
    const listeners = []
    let fragChunks = []

    const writeFrame = (opcode, payload) => {
      const len = payload.length
      const mask = crypto.randomBytes(4)
      let header
      if (len < 126) {
        header = Buffer.alloc(6)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | len
        mask.copy(header, 2)
      } else if (len < 65536) {
        header = Buffer.alloc(8)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | 126
        header.writeUInt16BE(len, 2)
        mask.copy(header, 4)
      } else {
        header = Buffer.alloc(14)
        header[0] = 0x80 | opcode
        header[1] = 0x80 | 127
        header.writeBigUInt64BE(BigInt(len), 2)
        mask.copy(header, 10)
      }
      const masked = Buffer.allocUnsafe(len)
      for (let i = 0; i < len; i++) masked[i] = payload[i] ^ mask[i & 3]
      socket.write(Buffer.concat([header, masked]))
    }

    socket.on('connect', () => {
      socket.write(
        `GET ${u.pathname}${u.search} HTTP/1.1\r\nHost: ${u.host}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: ${key}\r\nSec-WebSocket-Version: 13\r\n\r\n`,
      )
    })
    socket.on('error', (err) => {
      if (!handshakeDone) reject(err)
    })
    socket.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!handshakeDone) {
        const end = buf.indexOf('\r\n\r\n')
        if (end < 0) return
        buf = buf.subarray(end + 4)
        handshakeDone = true
        resolve({
          send: (text) => writeFrame(0x1, Buffer.from(text, 'utf8')),
          onMessage: (fn) => listeners.push(fn),
          close: () => socket.destroy(),
        })
      }
      while (buf.length >= 2) {
        const fin = (buf[0] & 0x80) !== 0
        const opcode = buf[0] & 0x0f
        const masked = (buf[1] & 0x80) !== 0
        let len = buf[1] & 0x7f
        let offset = 2
        if (len === 126) {
          if (buf.length < 4) return
          len = buf.readUInt16BE(2)
          offset = 4
        } else if (len === 127) {
          if (buf.length < 10) return
          len = Number(buf.readBigUInt64BE(2))
          offset = 10
        }
        if (masked) offset += 4
        if (buf.length < offset + len) return
        const data = buf.subarray(offset, offset + len)
        buf = buf.subarray(offset + len)
        if (opcode === 0x9) writeFrame(0xa, data)
        else if (opcode === 0x8) socket.end()
        else if (opcode === 0x1 || opcode === 0x0) {
          fragChunks.push(data)
          if (fin) {
            const text = Buffer.concat(fragChunks).toString('utf8')
            fragChunks = []
            for (const fn of listeners) fn(text)
          }
        }
      }
    })
  })
}

async function openCdp(wsUrl) {
  const ws = await openCdpSocket(wsUrl)
  let nextId = 1
  const pending = new Map()
  const eventWaiters = new Map()
  ws.onMessage((raw) => {
    const msg = JSON.parse(raw)
    if (msg.id && pending.has(msg.id)) {
      const p = pending.get(msg.id)
      pending.delete(msg.id)
      clearTimeout(p.timer)
      if (msg.error) p.rej(new Error(msg.error.message || JSON.stringify(msg.error)))
      else p.res(msg.result)
    } else if (msg.method && eventWaiters.has(msg.method)) {
      const list = eventWaiters.get(msg.method)
      eventWaiters.delete(msg.method)
      for (const fn of list) fn(msg.params)
    }
  })
  const send = (method, params = {}, timeoutMs = 8000) =>
    new Promise((res, rej) => {
      const id = nextId++
      const timer = setTimeout(() => {
        pending.delete(id)
        rej(new Error(`CDP timeout on ${method}`))
      }, timeoutMs)
      pending.set(id, { res, rej, timer })
      ws.send(JSON.stringify({ id, method, params }))
    })
  const waitEvent = (method, timeoutMs = 8000) =>
    new Promise((res, rej) => {
      const list = eventWaiters.get(method) || []
      const timer = setTimeout(() => {
        const cur = eventWaiters.get(method)
        if (cur) eventWaiters.set(method, cur.filter((x) => x !== onEvent))
        rej(new Error(`CDP event timeout on ${method}`))
      }, timeoutMs)
      const onEvent = (params) => {
        clearTimeout(timer)
        res(params)
      }
      list.push(onEvent)
      eventWaiters.set(method, list)
    })
  const navigate = async (url) => {
    const loaded = waitEvent('Page.loadEventFired')
    await send('Page.navigate', { url })
    await loaded
  }
  const evalJs = async (expression) => {
    const out = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
    if (out.exceptionDetails) {
      throw new Error(out.exceptionDetails.exception?.description || out.exceptionDetails.text)
    }
    return out.result?.value
  }
  return { send, navigate, evalJs, close: () => ws.close() }
}

async function runBrowserTests() {
  const chromePath = findChrome()
  if (!chromePath) throw new Error('Chrome not found')

  const nowMs = Date.now()
  const t0 = new Date(nowMs - 15_000).toISOString()
  const t1 = new Date(nowMs - 10_000).toISOString()
  const t2 = new Date(nowMs - 4_000).toISOString()

  let mode = 'edit'
  const buildConvoEntries = () => {
    if (mode === 'unknown') {
      return [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: t0, parts: [{ kind: 'text', text: 'Run custom probe' }] },
        {
          seq: 2,
          rev: 1,
          id: 'a1',
          role: 'assistant',
          ts: t1,
          parts: [
            { kind: 'tool', tool: { id: 'done1', name: 'Read', detail: '/srv/corral/web/src/app.tsx', done: true, result: 'ok' } },
            { kind: 'tool', tool: { id: 'unk1', name: 'CustomBuildProbe', detail: 'verify-artifact-checksum --strict', done: false, started_at: t2 } },
          ],
        },
      ]
    }
    return [
      { seq: 1, rev: 1, id: 'u1', role: 'user', ts: t0, parts: [{ kind: 'text', text: 'Update parser' }] },
      {
        seq: 2,
        rev: 1,
        id: 'a1',
        role: 'assistant',
        ts: t1,
        parts: [
          { kind: 'tool', tool: { id: 'done1', name: 'Read', detail: '/home/dev/corral/internal/convo/turn_summary.go', done: true, result: 'ok' } },
          { kind: 'tool', tool: { id: 'edit1', name: 'Edit', detail: '/home/dev/corral/internal/convo/turn_summary.go', done: false, started_at: t2 } },
        ],
      },
    ]
  }

  const appServer = http.createServer((req, res) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    const p = u.pathname
    if (p === '/api/bootstrap') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        instance: 'inst-d',
        setup: false,
        user: { id: 7, username: 'alice', display_name: 'Alice', role: 'admin', has_password: true },
        oidc: { enabled: false, button: '' },
        allow_password: true,
        require_totp: false,
        version: 'v0.2.0',
      }))
      return
    }
    if (p === '/api/hosts') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify([{ id: 1, name: 'dev-host', address: '10.0.0.1', port: 22, username: 'dev', auth: 'key', status: 'online' }]))
      return
    }
    if (p === '/api/sessions') {
      res.writeHead(200, { 'Content-Type': 'application/json', 'X-Corral-Instance': 'inst-d' })
      res.end(JSON.stringify([
        {
          id: 'sess-d',
          host_id: 1,
          host_name: 'dev-host',
          state: 'running',
          persistence: 'herdr',
          mux_session: 'main',
          created_at: Math.floor(nowMs / 1000) - 600,
          meta: {
            t: 'herdr',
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
                    title: 'Fix parser',
                    status: 'working',
                    since: nowMs - 15_000,
                    cwd: '/home/dev/corral',
                    session: 'claude-s1',
                  },
                ],
              },
            ],
          },
        },
      ]))
      return
    }
    if (p === '/api/sessions/sess-d/conversation') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({
        available: true,
        bind: { pane: 'w1:p1', pid: 4200, start: 100, session: 'claude-s1', agent: 'claude' },
        agent_status: 'busy',
        title: 'Fix parser',
        gen: 1,
        rev: 1,
        older: false,
        meta: { model: 'claude-opus-4-6', mode: 'default', branch: 'main' },
        running: [],
        entries: buildConvoEntries(),
      }))
      return
    }
    if (p === '/api/corrald/notices') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end(JSON.stringify({ notices: [], scope_changes: [] }))
      return
    }
    if (p === '/api/shared' || p === '/api/credentials') {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('[]')
      return
    }
    if (p.startsWith('/api/')) {
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('{}')
      return
    }
    const fp = path.join(distDir, p === '/' ? 'index.html' : p.replace(/^\/+/, ''))
    try {
      const data = readFileSync(fp)
      res.writeHead(200, { 'Content-Type': MIME[path.extname(fp)] || 'application/octet-stream' })
      res.end(data)
    } catch {
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(readFileSync(path.join(distDir, 'index.html')))
    }
  })

  await new Promise((r) => appServer.listen(0, '127.0.0.1', r))
  const port = appServer.address().port
  const baseUrl = `http://127.0.0.1:${port}`
  const userDataDir = mkdtempSync(path.join(os.tmpdir(), 'corral-d-verbs-'))
  let proc = null
  let cdp = null

  try {
    proc = spawn(chromePath, [
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ], {
      stdio: ['ignore', 'pipe', 'pipe'],
      env: { ...process.env, XDG_CONFIG_HOME: userDataDir, XDG_CACHE_HOME: userDataDir },
    })
    const wsUrl = await new Promise((resolve, reject) => {
      let stderr = ''
      const timer = setTimeout(() => reject(new Error(`Chrome start timeout: ${stderr}`)), 15000)
      proc.stderr.on('data', (d) => {
        stderr += d.toString()
        const m = stderr.match(/DevTools listening on (ws:\/\/[^\s]+)/)
        if (m) {
          clearTimeout(timer)
          resolve(m[1])
        }
      })
    })
    const pageTarget = await waitPageTarget(Number(new URL(wsUrl).port))
    cdp = await openCdp(pageTarget.webSocketDebuggerUrl)
    await cdp.send('Page.enable')
    await cdp.send('Runtime.enable')
    await cdp.navigate(`${baseUrl}/`)

    for (const lang of ['zh-CN', 'en']) {
      for (const vp of [{ w: 390, h: 844 }, { w: 820, h: 1180 }, { w: 1440, h: 900 }]) {
        mode = 'edit'
        await cdp.send('Emulation.setDeviceMetricsOverride', {
          width: vp.w,
          height: vp.h,
          deviceScaleFactor: 1,
          mobile: vp.w < 700,
        })
        await cdp.evalJs(`localStorage.setItem('corral.lang', ${JSON.stringify(lang)})`)
        await cdp.navigate('about:blank')
        await cdp.navigate(`${baseUrl}/agents?s=sess-d&pane=w1%3Ap1`)
        await waitViewportReady(cdp.evalJs, vp.w, vp.h, { mobile: vp.w < 700 })

        const bar = await waitFor(`runbar edit (${lang}@${vp.w})`, () =>
          cdp.evalJs(`(() => {
            const tool = document.querySelector('.convo-runbar-tool')?.textContent?.trim()
            const desc = document.querySelector('.convo-runbar-desc')?.textContent?.trim()
            if (!tool || !desc) return null
            return { tool, desc }
          })()`),
        )
        const wantEdit = lang === 'zh-CN' ? '修改' : 'Edited'
        assert.equal(bar.tool, wantEdit, `${lang}@${vp.w}: running bar must use unified verb`)
        assert.equal(bar.desc, '…/internal/convo/turn_summary.go', `${lang}@${vp.w}: path truncation unchanged`)

        // Expand running bar detail -> detail title must ALSO use unified verb, body keeps full path.
        await cdp.evalJs(`document.querySelector('.convo-runbar-info')?.click()`)
        const detail = await waitFor(`runbar detail (${lang}@${vp.w})`, () =>
          cdp.evalJs(`(() => {
            const title = document.querySelector('.convo-runbar-detail-title')?.textContent?.trim()
            const body = document.querySelector('.convo-runbar-detail-body')?.textContent?.trim()
            if (!title) return null
            return { title, body }
          })()`),
        )
        assert.equal(detail.title, wantEdit, `${lang}@${vp.w}: expanded detail title must match unified verb`)
        assert.equal(detail.body, '/home/dev/corral/internal/convo/turn_summary.go')

        // Expand step group -> ToolRow verb for Edit matches running bar verb identically.
        await cdp.evalJs(`document.querySelector('.convo-work-head')?.click()`)
        const stepVerb = await waitFor(`step row (${lang}@${vp.w})`, () =>
          cdp.evalJs(`document.querySelector('[data-tool="edit1"] .convo-step-verb')?.textContent?.trim() || ''`),
        )
        assert.equal(stepVerb, bar.tool, `${lang}@${vp.w}: running bar and step group must use the exact same verb`)
      }

      // Unknown tool fallback check at 1440 in both languages.
      mode = 'unknown'
      await cdp.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
      await cdp.navigate('about:blank')
      await cdp.navigate(`${baseUrl}/agents?s=sess-d&pane=w1%3Ap1`)
      await waitViewportReady(cdp.evalJs, 1440, 900, { mobile: false })
      const unkBar = await waitFor(`runbar unknown (${lang})`, () =>
        cdp.evalJs(`(() => {
          const tool = document.querySelector('.convo-runbar-tool')?.textContent?.trim()
          const desc = document.querySelector('.convo-runbar-desc')?.textContent?.trim()
          return tool && desc ? tool : ''
        })()`),
      )
      assert.equal(unkBar, 'CustomBuildProbe', `${lang}: unknown tool must display raw name in running bar`)
      await cdp.evalJs(`document.querySelector('.convo-runbar-info')?.click()`)
      const unkTitle = await waitFor(`runbar unknown detail (${lang})`, () =>
        cdp.evalJs(`document.querySelector('.convo-runbar-detail-title')?.textContent?.trim() || ''`),
      )
      assert.equal(unkTitle, 'CustomBuildProbe', `${lang}: unknown tool must display raw name in detail title`)
    }
    console.log('runbar-tool-verbs browser tests (zh-CN + en x 390/820/1440 + unknown tool): passed')
  } finally {
    try { cdp?.close() } catch { /* ignore */ }
    try { proc?.kill('SIGKILL') } catch { /* ignore */ }
    try { appServer?.closeAllConnections?.() } catch { /* ignore */ }
    try { appServer?.close() } catch { /* ignore */ }
    try { rmSync(userDataDir, { recursive: true, force: true }) } catch { /* ignore */ }
  }
}

await runUnitTests()
await runBrowserTests()
