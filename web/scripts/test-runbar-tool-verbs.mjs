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
import { appDist } from './app-dist.mjs'

let distDir = '' // the app as built from these sources; set before the browser part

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
  assert.equal(typeof convoItems.toolRunningVerbLabel, 'function', '#15: convoItems must export toolRunningVerbLabel')

  // Every Verb in VERB_SAID must define a dedicated progressive i18n key (`ing`) in both languages.
  for (const lang of ['zh-CN', 'en']) {
    i18n.setLang(lang)
    for (const [verb, entry] of Object.entries(convoItems.VERB_SAID)) {
      assert.ok(entry.ing, `#15: VERB_SAID.${verb} must define an ing i18n key`)
      const val = i18n.t(entry.ing)
      assert.notEqual(val, entry.ing, `#15: missing ${lang} translation for ${entry.ing}`)
      assert.ok(!val.includes('{s}'), `#15: ${entry.ing} must be a standalone short verb without {s}, got ${val}`)
    }
  }

  // Verify Conversation.tsx wires RunningStatusBar through toolRunningVerbLabel and ToolRow through toolVerbLabel.
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(
    convoSrc,
    /RunningStatusBar[\s\S]*?toolDisplayName:\s*\(name,\s*tool\)\s*=>[\s\S]*?toolRunningVerbLabel\(name\)/,
    '#15: RunningStatusBar must use progressive toolRunningVerbLabel while preserving stdinSaid',
  )
  assert.match(
    convoSrc,
    /convo-step-verb['"]\}>\{tool\.stdin \? stdinSaid\(tool\.stdin\)\.verb : toolVerbLabel\(tool\.name\)\}/,
    'ToolRow must keep completed toolVerbLabel',
  )

  // #16: Object.prototype property names must NOT crash or misresolve verbOf / toolVerbLabel / toolRunningVerbLabel.
  for (const protoName of ['constructor', 'toString', '__proto__', 'valueOf', 'hasOwnProperty']) {
    assert.equal(convoItems.verbOf(protoName), null, `#16: verbOf(${protoName}) must be null`)
    for (const lang of ['zh-CN', 'en']) {
      i18n.setLang(lang)
      assert.equal(convoItems.toolVerbLabel(protoName), protoName, `#16: toolVerbLabel(${protoName})`)
      assert.equal(convoItems.toolRunningVerbLabel(protoName), protoName, `#16: toolRunningVerbLabel(${protoName})`)
    }
  }

  // #16: Verify other audited terminal/ plain-object lookups reject Object.prototype keys safely.
  {
    const sendTextUrl = loadTs('../src/terminal/sendText.ts')
    const multiUrl = loadTs('../src/terminal/composerMultiline.ts', { './sendText': sendTextUrl })
    const multi = await import(multiUrl)
    assert.equal(multi.normalizeKnownAgent('constructor'), null, '#16: normalizeKnownAgent(constructor) must be null')
    assert.equal(multi.normalizeKnownAgent('toString'), null, '#16: normalizeKnownAgent(toString) must be null')

    const paneEnvUrl = loadTs('../src/terminal/paneEnv.ts')
    const paneEnv = await import(paneEnvUrl)
    assert.equal(paneEnv.isEnvRevealed({ name: 'toString', value: 'x', sensitive: true }, {}), false, '#16: paneEnv.isEnvRevealed(toString)')
    const st = paneEnv.createPaneEnvRevealState()
    assert.equal(paneEnv.isPaneEnvRevealCurrent(st, 'constructor', { epoch: 0, seq: 1 }), false, '#16: paneEnv.isPaneEnvRevealCurrent(constructor)')

    const structPermStub = 'data:text/javascript,export const classifyPermSubmitError=()=>"error";export const getQuestionDraft=()=>({});export const permDeadlineMs=()=>0;'
    const codexPermUrl = loadTs('../src/terminal/codexPermLogic.ts', { './structuredPermLogic': structPermStub })
    const codexPerm = await import(codexPermUrl)
    const cmdView = codexPerm.parseCodexCommandRequest({
      agent_kind: 'codex',
      request_id: 'r1',
      tool_name: 'codex.command',
      tool_input: { command: 'ls', available_decisions: ['constructor', 'toString', '__proto__'] },
    })
    assert.equal(cmdView?.fallbackOnly, true, '#16: parseCodexCommandRequest must ignore prototype property names in available_decisions')

    const screenDecorUrl = loadTs('../src/terminal/screenDecor.ts')
    const noticeDlgUrl = loadTs('../src/terminal/noticeDialog.ts', { './screenDecor': screenDecorUrl })
    const noticeDlg = await import(noticeDlgUrl)
    assert.equal(noticeDlg.readNoticeDialog(['constructor']), null, '#16: readNoticeDialog([constructor]) must be null')

    const newAgentPolUrl = loadTs('../src/terminal/newAgentPolicy.ts', {
      '../i18n': i18nUrl,
      '../storage': storageStub,
      './agents': 'data:text/javascript,export const AGENT_ORDER=[];',
      './hostSessionPicker': 'data:text/javascript,export const buildHostOpenOptions=()=>[];',
    })
    const newAgentPol = await import(newAgentPolUrl)
    assert.equal(newAgentPol.openCodeGroupInfo('constructor/my-model')?.title, 'constructor', '#16: openCodeGroupInfo(constructor/...) must not return Object.prototype.constructor')
  }

  // #17 & R3 #7: Task-reading, command-output-reading, goal-reading, and cron list/delete tools keep category() unchanged.
  assert.equal(convoItems.category('BashOutput'), 'cmd', '#17: category(BashOutput) must remain cmd')
  assert.equal(convoItems.category('TaskList'), 'other', '#17: category(TaskList) must remain other')
  assert.equal(convoItems.category('TodoRead'), 'other', '#17: category(TodoRead) must remain other')
  assert.equal(convoItems.category('get_goal'), 'other', 'R3 #7: category(get_goal) must remain other')
  assert.equal(convoItems.category('CronList'), 'other', 'R3 #7: category(CronList) must remain other')
  assert.equal(convoItems.category('CronDelete'), 'other', 'R3 #7: category(CronDelete) must remain other')

  // Exhaustive matrix across Claude Code, Codex, Devin, OpenCode, and Antigravity:
  // [toolName, doneZh, doneEn, ingZh, ingEn]
  const EXPECTED = [
    // Claude Code
    ['Bash', '运行', 'Ran', '正在运行', 'Running'],
    ['BashOutput', '查看输出', 'Checked output', '正在查看输出', 'Checking output'],
    ['TaskOutput', '查看输出', 'Checked output', '正在查看输出', 'Checking output'],
    ['Read', '读取', 'Read', '正在读取', 'Reading'],
    ['LS', '读取', 'Read', '正在读取', 'Reading'],
    ['Edit', '修改', 'Edited', '正在修改', 'Editing'],
    ['MultiEdit', '修改', 'Edited', '正在修改', 'Editing'],
    ['NotebookEdit', '修改', 'Edited', '正在修改', 'Editing'],
    ['Write', '写入', 'Wrote', '正在写入', 'Writing'],
    ['Grep', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['Glob', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['WebSearch', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['ToolSearch', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['WebFetch', '打开', 'Fetched', '正在打开', 'Fetching'],
    ['Agent', '子智能体', 'Subagent', '子智能体运行中', 'Running subagent'],
    ['Task', '子智能体', 'Subagent', '子智能体运行中', 'Running subagent'],
    ['TaskCreate', '任务', 'Task', '正在更新任务', 'Updating tasks'],
    ['TaskUpdate', '任务', 'Task', '正在更新任务', 'Updating tasks'],
    ['TaskList', '查看任务', 'Checked tasks', '正在查看任务', 'Checking tasks'],
    ['TaskGet', '查看任务', 'Checked tasks', '正在查看任务', 'Checking tasks'],
    ['TodoWrite', '任务', 'Task', '正在更新任务', 'Updating tasks'],
    ['TodoRead', '查看任务', 'Checked tasks', '正在查看任务', 'Checking tasks'],
    ['AskUserQuestion', '提问', 'Asked', '正在提问', 'Asking'],
    ['ExitPlanMode', '提出计划', 'Proposed a plan', '正在制定计划', 'Planning'],
    ['Monitor', '等待', 'Waited for', '正在等待', 'Waiting'],
    ['Sleep', '等待', 'Waited for', '正在等待', 'Waiting'],
    ['TaskStop', '停止', 'Stopped', '正在停止', 'Stopping'],
    ['KillShell', '停止', 'Stopped', '正在停止', 'Stopping'],
    ['Artifact', '页面', 'Artifact', '正在处理页面', 'Using artifact'],
    ['ArtifactData', '页面', 'Artifact', '正在处理页面', 'Using artifact'],
    ['SendMessage', '发消息', 'Sent to', '正在发消息', 'Sending'],
    ['Skill', '技能', 'Skill', '正在运行技能', 'Running skill'],
    ['ListAgents', '智能体列表', 'Agents', '正在列出智能体', 'Listing agents'],
    ['CronCreate', '定时', 'Scheduled', '正在安排定时', 'Scheduling'],
    ['CronDelete', '删除定时任务', 'Removed schedule', '正在删除定时任务', 'Removing schedule'],
    ['CronList', '查看定时任务', 'Checked schedules', '正在查看定时任务', 'Checking schedules'],
    ['ScheduleWakeup', '定时', 'Scheduled', '正在安排定时', 'Scheduling'],
    ['advisor', '问顾问', 'Asked the advisor', '正在问顾问', 'Asking advisor'],

    // Codex
    ['exec_command', '运行', 'Ran', '正在运行', 'Running'],
    ['shell_command', '运行', 'Ran', '正在运行', 'Running'],
    ['shell', '运行', 'Ran', '正在运行', 'Running'],
    ['local_shell', '运行', 'Ran', '正在运行', 'Running'],
    ['container.exec', '运行', 'Ran', '正在运行', 'Running'],
    ['write_stdin', '运行', 'Ran', '正在运行', 'Running'],
    ['apply_patch', '修改', 'Edited', '正在修改', 'Editing'],
    ['patch', '修改', 'Edited', '正在修改', 'Editing'],
    ['view_image', '读取', 'Read', '正在读取', 'Reading'],
    ['web__run', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['web_run', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['update_plan', '任务', 'Task', '正在更新任务', 'Updating tasks'],
    ['request_user_input', '提问', 'Asked', '正在提问', 'Asking'],
    ['request_user_input_async', '提问', 'Asked', '正在提问', 'Asking'],
    ['create_goal', '目标', 'Goal', '正在推进目标', 'Updating goal'],
    ['update_goal', '目标', 'Goal', '正在推进目标', 'Updating goal'],
    ['get_goal', '查看目标', 'Checked goal', '正在查看目标', 'Checking goal'],
    ['sleep', '等待', 'Waited for', '正在等待', 'Waiting'],
    ['wait', '等待', 'Waited for', '正在等待', 'Waiting'],
    ['wait_agent', '等待', 'Waited for', '正在等待', 'Waiting'],
    ['spawn_agent', '子智能体', 'Subagent', '子智能体运行中', 'Running subagent'],
    ['send_message', '发消息', 'Sent to', '正在发消息', 'Sending'],
    ['send_input', '发消息', 'Sent to', '正在发消息', 'Sending'],
    ['list_agents', '智能体列表', 'Agents', '正在列出智能体', 'Listing agents'],
    ['close_agent', '停止', 'Stopped', '正在停止', 'Stopping'],

    // Devin
    ['exec', '运行', 'Ran', '正在运行', 'Running'],
    ['read', '读取', 'Read', '正在读取', 'Reading'],
    ['edit', '修改', 'Edited', '正在修改', 'Editing'],
    ['write', '写入', 'Wrote', '正在写入', 'Writing'],
    ['grep', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['find_file_by_name', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['web_search', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['todo_write', '任务', 'Task', '正在更新任务', 'Updating tasks'],
    ['get_output', '查看输出', 'Checked output', '正在查看输出', 'Checking output'],
    ['kill_shell', '停止', 'Stopped', '正在停止', 'Stopping'],

    // OpenCode
    ['bash', '运行', 'Ran', '正在运行', 'Running'],
    ['multiedit', '修改', 'Edited', '正在修改', 'Editing'],
    ['glob', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['list', '读取', 'Read', '正在读取', 'Reading'],
    ['webfetch', '打开', 'Fetched', '正在打开', 'Fetching'],
    ['websearch', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['codesearch', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['task', '子智能体', 'Subagent', '子智能体运行中', 'Running subagent'],
    ['todowrite', '任务', 'Task', '正在更新任务', 'Updating tasks'],
    ['todoread', '查看任务', 'Checked tasks', '正在查看任务', 'Checking tasks'],
    ['skill', '技能', 'Skill', '正在运行技能', 'Running skill'],
    ['question', '提问', 'Asked', '正在提问', 'Asking'],
    ['subagent', '子智能体', 'Subagent', '子智能体运行中', 'Running subagent'],

    // Antigravity
    ['run_command', '运行', 'Ran', '正在运行', 'Running'],
    ['read_file', '读取', 'Read', '正在读取', 'Reading'],
    ['write_file', '写入', 'Wrote', '正在写入', 'Writing'],
    ['edit_file', '修改', 'Edited', '正在修改', 'Editing'],
    ['replace_file_content', '修改', 'Edited', '正在修改', 'Editing'],
    ['multi_replace_file_content', '修改', 'Edited', '正在修改', 'Editing'],
    ['grep_search', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['find_by_name', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['list_dir', '读取', 'Read', '正在读取', 'Reading'],
    ['search_web', '搜索', 'Searched', '正在搜索', 'Searching'],
    ['read_url_content', '打开', 'Fetched', '正在打开', 'Fetching'],
    ['web_fetch', '打开', 'Fetched', '正在打开', 'Fetching'],
    ['ask_question', '提问', 'Asked', '正在提问', 'Asking'],
    ['invoke_subagent', '子智能体', 'Subagent', '子智能体运行中', 'Running subagent'],
    ['schedule', '定时', 'Scheduled', '正在安排定时', 'Scheduling'],

    // MCP
    ['mcp__playwright__browser_click', '浏览器', 'Browser', '正在操作浏览器', 'Using browser'],
    ['mcp__notion__get_page', '文档', 'Document', '正在处理文档', 'Working on doc'],
    ['mcp__github__list_issues', '工具', 'Called', '正在调用工具', 'Calling tool'],

    // Unknown -> raw tool name unchanged
    ['CustomBuildTool', 'CustomBuildTool', 'CustomBuildTool', 'CustomBuildTool', 'CustomBuildTool'],
    ['my_unknown_tool', 'my_unknown_tool', 'my_unknown_tool', 'my_unknown_tool', 'my_unknown_tool'],
  ]

  for (const [lang, doneCol, ingCol] of [['zh-CN', 1, 3], ['en', 2, 4]]) {
    i18n.setLang(lang)
    for (const row of EXPECTED) {
      const name = row[0]
      const wantDone = row[doneCol]
      const wantIng = row[ingCol]
      assert.equal(convoItems.toolVerbLabel(name), wantDone, `${lang}: toolVerbLabel(${name})`)
      assert.equal(convoItems.toolRunningVerbLabel(name), wantIng, `${lang}: toolRunningVerbLabel(${name})`)

      const part = { kind: 'tool', tool: { id: 't1', name, detail: '/repo/a/b/c/file.ts', done: false } }
      const bar = runningBar.resolveRunningBarInfo({
        list: [{ kind: 'work', key: 'w1', steps: [part], live: true, moving: true, busy: part }],
        thinkingLabel: 'Thinking',
        workingLabel: 'Working',
        toolDisplayName: convoItems.toolRunningVerbLabel,
        thoughtTitleOf: (s) => s,
        partTimeOf: () => undefined,
      })
      assert.equal(bar.toolLabel, wantIng, `${lang}: runbar toolLabel for ${name} must use progressive verb`)
    }
  }

  // Raw file & command tools also get clean path shortening and leading-cd stripping in running bar.
  i18n.setLang('zh-CN')
  const agyEdit = { kind: 'tool', tool: { id: 'e1', name: 'edit_file', detail: '/home/dev/project/internal/convo/agy.go', done: false } }
  const agyEditInfo = runningBar.resolveRunningBarInfo({
    list: [{ kind: 'work', key: 'w1', steps: [agyEdit], live: true, moving: true, busy: agyEdit }],
    thinkingLabel: '思考中',
    workingLabel: '工作中',
    toolDisplayName: convoItems.toolRunningVerbLabel,
    thoughtTitleOf: (s) => s,
    partTimeOf: () => undefined,
  })
  assert.equal(agyEditInfo.toolLabel, '正在修改')
  assert.equal(agyEditInfo.desc, '…/internal/convo/agy.go')
  assert.equal(agyEditInfo.fullText, '/home/dev/project/internal/convo/agy.go')

  const agyCmd = { kind: 'tool', tool: { id: 'c1', name: 'run_command', detail: 'cd /home/dev/project && go test ./...', done: false } }
  const agyCmdInfo = runningBar.resolveRunningBarInfo({
    list: [{ kind: 'work', key: 'w2', steps: [agyCmd], live: true, moving: true, busy: agyCmd }],
    thinkingLabel: '思考中',
    workingLabel: '工作中',
    toolDisplayName: convoItems.toolRunningVerbLabel,
    thoughtTitleOf: (s) => s,
    partTimeOf: () => undefined,
  })
  assert.equal(agyCmdInfo.toolLabel, '正在运行')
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
    if (mode === 'longest') {
      return [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: t0, parts: [{ kind: 'text', text: 'Inspect subagent' }] },
        {
          seq: 2,
          rev: 1,
          id: 'a1',
          role: 'assistant',
          ts: t1,
          parts: [
            { kind: 'tool', tool: { id: 'done1', name: 'TaskList', detail: 'sprint-backlog', done: true, result: 'ok' } },
            { kind: 'tool', tool: { id: 'long1', name: 'Agent', detail: 'Audit every API route for rate limits', done: false, started_at: t2 } },
          ],
        },
      ]
    }
    if (mode === 'proto') {
      return [
        { seq: 1, rev: 1, id: 'u1', role: 'user', ts: t0, parts: [{ kind: 'text', text: 'Run prototype tool' }] },
        {
          seq: 2,
          rev: 1,
          id: 'a1',
          role: 'assistant',
          ts: t1,
          parts: [
            { kind: 'tool', tool: { id: 'proto1', name: 'constructor', detail: 'check-schema --strict', done: false, started_at: t2 } },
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

  distDir = await appDist()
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
            const textEl = document.querySelector('.convo-runbar-text')
            const toolEl = document.querySelector('.convo-runbar-tool')
            const descEl = document.querySelector('.convo-runbar-desc')
            const rowEl = document.querySelector('.convo-runbar-row')
            const tool = toolEl?.textContent?.trim()
            const desc = descEl?.textContent?.trim()
            if (!tool || !desc || !textEl || !descEl || !rowEl) return null
            const textRect = textEl.getBoundingClientRect()
            const descRect = descEl.getBoundingClientRect()
            const rowRect = rowEl.getBoundingClientRect()
            return {
              tool,
              desc,
              visibleDescW: Math.max(0, Math.min(textRect.right, descRect.right) - descRect.left),
              rowRight: rowRect.right,
            }
          })()`),
        )
        const wantBarEdit = lang === 'zh-CN' ? '正在修改' : 'Editing'
        const wantDoneEdit = lang === 'zh-CN' ? '修改' : 'Edited'
        assert.equal(bar.tool, wantBarEdit, `${lang}@${vp.w}: running bar must use progressive verb`)
        assert.equal(bar.desc, '…/internal/convo/turn_summary.go', `${lang}@${vp.w}: path truncation unchanged`)
        assert.ok(bar.visibleDescW >= 80, `${lang}@${vp.w}: #15 desc must remain clearly visible, got ${bar.visibleDescW}px`)
        assert.ok(bar.rowRight <= vp.w + 1, `${lang}@${vp.w}: runbar must not overflow viewport`)

        // Expand running bar detail -> detail title must ALSO use progressive verb, body keeps full path.
        await cdp.evalJs(`document.querySelector('.convo-runbar-info')?.click()`)
        const detail = await waitFor(`runbar detail (${lang}@${vp.w})`, () =>
          cdp.evalJs(`(() => {
            const title = document.querySelector('.convo-runbar-detail-title')?.textContent?.trim()
            const body = document.querySelector('.convo-runbar-detail-body')?.textContent?.trim()
            if (!title) return null
            return { title, body }
          })()`),
        )
        assert.equal(detail.title, wantBarEdit, `${lang}@${vp.w}: expanded detail title must match progressive verb`)
        assert.equal(detail.body, '/home/dev/corral/internal/convo/turn_summary.go')

        // Expand step group -> completed ToolRow keeps past/completed verb ("修改" / "Edited").
        await cdp.evalJs(`document.querySelector('.convo-work-head')?.click()`)
        const stepVerb = await waitFor(`step row (${lang}@${vp.w})`, () =>
          cdp.evalJs(`document.querySelector('[data-tool="edit1"] .convo-step-verb')?.textContent?.trim() || ''`),
        )
        assert.equal(stepVerb, wantDoneEdit, `${lang}@${vp.w}: completed step group row must keep completed verb`)
      }

      // #15: Check longest progressive verb at 390px width does NOT squeeze out description.
      mode = 'longest'
      await cdp.send('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 1, mobile: true })
      await cdp.navigate('about:blank')
      await cdp.navigate(`${baseUrl}/agents?s=sess-d&pane=w1%3Ap1`)
      await waitViewportReady(cdp.evalJs, 390, 844, { mobile: true })
      const longBar = await waitFor(`runbar longest (${lang}@390)`, () =>
        cdp.evalJs(`(() => {
          const textEl = document.querySelector('.convo-runbar-text')
          const toolEl = document.querySelector('.convo-runbar-tool')
          const descEl = document.querySelector('.convo-runbar-desc')
          const rowEl = document.querySelector('.convo-runbar-row')
          const tool = toolEl?.textContent?.trim()
          const desc = descEl?.textContent?.trim()
          if (!tool || !desc || !textEl || !descEl || !rowEl) return null
          const textRect = textEl.getBoundingClientRect()
          const descRect = descEl.getBoundingClientRect()
          const rowRect = rowEl.getBoundingClientRect()
          return {
            tool,
            desc,
            visibleDescW: Math.max(0, Math.min(textRect.right, descRect.right) - descRect.left),
            rowRight: rowRect.right,
          }
        })()`),
      )
      assert.equal(longBar.tool, lang === 'zh-CN' ? '子智能体运行中' : 'Running subagent')
      assert.ok(longBar.visibleDescW >= 60, `${lang}@390: #15 longest label must leave >= 60px for desc, got ${longBar.visibleDescW}px`)
      assert.ok(longBar.rowRight <= 391, `${lang}@390: runbar must not overflow 390px viewport`)

      // #16: Custom tool named "constructor" renders cleanly without throwing.
      mode = 'proto'
      await cdp.send('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
      await cdp.navigate('about:blank')
      await cdp.navigate(`${baseUrl}/agents?s=sess-d&pane=w1%3Ap1`)
      await waitViewportReady(cdp.evalJs, 1440, 900, { mobile: false })
      const protoBar = await waitFor(`runbar proto (${lang})`, () =>
        cdp.evalJs(`(() => {
          const tool = document.querySelector('.convo-runbar-tool')?.textContent?.trim()
          const desc = document.querySelector('.convo-runbar-desc')?.textContent?.trim()
          return tool && desc ? tool : ''
        })()`),
      )
      assert.equal(protoBar, 'constructor', `${lang}: #16 constructor custom tool must render safely as raw name`)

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
