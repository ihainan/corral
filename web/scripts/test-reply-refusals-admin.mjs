import assert from 'node:assert/strict'
import { appDist } from './app-dist.mjs'
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const shotDir = process.env.REFUSAL_SHOT_DIR ? resolve(process.env.REFUSAL_SHOT_DIR) : ''

// =========================================================================
// Part 1: Pure unit tests for human-readable diagnostic labels & i18n copy
// =========================================================================
function loadTsModule(relPath) {
  const src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18n = await import(loadTsModule('../src/i18n.ts'))

const adminSrc = readFileSync(fileURLToPath(new URL('../src/pages/Admin.tsx', import.meta.url)), 'utf8')
const adminAst = ts.createSourceFile('Admin.tsx', adminSrc, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
const transpileDecl = (name) => {
  const node = adminAst.statements.find(
    (s) =>
      (ts.isFunctionDeclaration(s) && s.name?.text === name) ||
      (ts.isVariableStatement(s) && s.declarationList.declarations.some((d) => ts.isIdentifier(d.name) && d.name.text === name)),
  )
  assert.ok(node, `expected declaration ${name} in Admin.tsx`)
  const raw = node.getText(adminAst).replace(/^export\s+/, '')
  return ts.transpileModule(raw, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

const helpersCode = [
  transpileDecl('formatDiagnosticAgentName'),
  transpileDecl('REFUSAL_REASON_ALIAS'),
  transpileDecl('canonicalRefusalReason'),
  transpileDecl('humanizeUnknownCode'),
  transpileDecl('refusalReasonLabel'),
  transpileDecl('buildRefusalReasonDisplayMap'),
  transpileDecl('refusalReasonDesc'),
  transpileDecl('formatRefusalKeysSent'),
  transpileDecl('formatRefusalKeysCell'),
].join('\n')

const {
  formatDiagnosticAgentName,
  refusalReasonLabel,
  buildRefusalReasonDisplayMap,
  refusalReasonDesc,
  formatRefusalKeysSent,
  formatRefusalKeysCell,
} = new Function(
  't',
  'hasKey',
  `${helpersCode}\nreturn { formatDiagnosticAgentName, refusalReasonLabel, buildRefusalReasonDisplayMap, refusalReasonDesc, formatRefusalKeysSent, formatRefusalKeysCell }`,
)(i18n.t, i18n.hasKey)

// Agent name formatting
assert.equal(formatDiagnosticAgentName('claude'), 'Claude Code')
assert.equal(formatDiagnosticAgentName('agy'), 'Antigravity')
assert.equal(formatDiagnosticAgentName('antigravity'), 'Antigravity')
assert.equal(formatDiagnosticAgentName('codex'), 'Codex')
assert.equal(formatDiagnosticAgentName('devin'), 'Devin')
assert.equal(formatDiagnosticAgentName('opencode'), 'OpenCode')
assert.equal(formatDiagnosticAgentName(''), '—')

const KNOWN_REASONS = [
  'screen_changed',
  'menu_unreadable',
  'prompt_content_mismatch',
  'screen_not_ready',
  'menu_changed',
  'prompt_changed',
  'state_changed',
  'instance_changed',
  'already_answered',
  'missing_call_id',
  'missing_instance_id',
  'ambiguous_call_id',
  'instance_ambiguous',
  'multiple_candidates',
  'call_id_mismatch',
  'pane_resized',
  'pane_moved',
  'pane_not_in_session',
  'agent_changed',
  'no_claude_process',
  'not_in_front',
  'not_waiting',
  'no_dialog',
  'alert_gone',
  'partial_sent',
  'typed_not_sent',
  'typed_check_failed',
  'approval_terminal_only',
  'busy',
  'herdr_busy',
  'ssh_channels_busy',
  'agent_busy',
  'clipped_unverifiable',
  'cannot_verify',
  'check_failed',
  'prompt_unverifiable',
  'log_unavailable',
  'log_unreadable',
  'log_rotated',
  'instance_not_found',
  'subagent_instance_not_found',
  'subagent_instance_ambiguous',
  'no_screen',
  'screen_cache_expired',
  'semantic_unavailable',
  'agent_unverified',
  'locate_unreadable',
  'corrald_unknown_result',
  'herdr_unavailable',
  'herdr_error',
  'pane_gone',
  'occupant_changed',
  'session_changed',
  'not_claude',
  'not_located',
  'box_draft',
  'too_many_logs',
  'restarting',
  'not_allowed',
  'send_failed',
  'enter_not_taken',
  'host_error',
  'dialog_open',
  'draft',
  'agent_waiting',
  'own_draft_corrald_outdated',
  'unsupported',
  'refused',
]

for (const lang of ['zh-CN', 'en']) {
  i18n.setLang(lang)
  assert.ok(i18n.t('admin.refusals.purpose').length > 20, `${lang} missing refusals.purpose`)
  assert.ok(i18n.t('admin.fallbacks.purpose').length > 20, `${lang} missing fallbacks.purpose`)
  assert.ok(i18n.t('admin.refusals.emptyBody').length > 10, `${lang} missing refusals.emptyBody`)
  assert.ok(i18n.t('admin.refusals.techDetails').length > 0, `${lang} missing refusals.techDetails`)

  for (const r of KNOWN_REASONS) {
    const label = refusalReasonLabel(r)
    const desc = refusalReasonDesc(r)
    assert.ok(label.length > 0 && !label.includes('_'), `${lang} reason label for ${r} must be human-readable: ${label}`)
    assert.ok(desc.length > 10 && !desc.includes('_'), `${lang} reason desc for ${r} must be human-readable: ${desc}`)
    if (lang === 'zh-CN') {
      assert.ok(!/[!！]/.test(label) && !/[!！]/.test(desc), `zh-CN copy for ${r} must not use exclamation marks`)
      assert.ok(!/[\p{Emoji_Presentation}\p{Extended_Pictographic}]/u.test(label + desc), `zh-CN copy for ${r} must not use emoji`)
    }
  }

  // Unknown future reason degrades gracefully without raw snake_case title
  const unkLabel = refusalReasonLabel('future_custom_guard')
  assert.ok(!unkLabel.includes('_'), `${lang} unknown reason label must not expose snake_case: ${unkLabel}`)
  assert.ok(unkLabel.includes('Future custom guard'), `${lang} unknown reason label should humanize code: ${unkLabel}`)
  assert.ok(refusalReasonDesc('future_custom_guard').length > 10)
}

i18n.setLang('zh-CN')
assert.equal(formatRefusalKeysSent(0, 'screen_changed'), '0（未发送任何按键）')
assert.equal(formatRefusalKeysSent(2, 'partial_sent'), '2（已发送部分按键，请核对终端）')
assert.equal(formatRefusalKeysSent(0, 'corrald_unknown_result'), '未知（守护进程在确认前失联）')
assert.equal(formatRefusalKeysCell(0, 'screen_changed'), '0')
assert.equal(formatRefusalKeysCell(0, 'corrald_unknown_result'), '?')
assert.equal(refusalReasonLabel('herdr_unavailable'), '无法连接会话守护服务（herdr）')
{
  const disp = buildRefusalReasonDisplayMap(['screen_changed', 'busy', 'ssh_channels_busy'])
  assert.equal(disp.screen_changed, '点击前终端画面已刷新', 'unique label should stay plain natural language')
  assert.equal(disp.busy, '终端通道正忙 (busy)', 'colliding alias must append raw code')
  assert.equal(disp.ssh_channels_busy, '终端通道正忙 (ssh_channels_busy)', 'colliding alias must append raw code')
}

i18n.setLang('en')
assert.equal(formatRefusalKeysSent(0, 'screen_changed'), '0 (no keys sent)')
assert.equal(formatRefusalKeysSent(2, 'partial_sent'), '2 (partial keys sent; check terminal)')
assert.equal(formatRefusalKeysSent(0, 'corrald_unknown_result'), 'Unknown (daemon lost contact before confirming)')
assert.equal(formatRefusalKeysCell(0, 'corrald_unknown_result'), '?')
assert.equal(refusalReasonLabel('herdr_unavailable'), 'Session service (herdr) unreachable')
{
  const disp = buildRefusalReasonDisplayMap(['screen_changed', 'busy', 'ssh_channels_busy'])
  assert.equal(disp.screen_changed, 'Terminal screen changed before click')
  assert.equal(disp.busy, 'Terminal channel was busy (busy)')
  assert.equal(disp.ssh_channels_busy, 'Terminal channel was busy (ssh_channels_busy)')
}

// =========================================================================
// Part 2: Headless Chrome E2E, geometry assertions & bilingual screenshots
// =========================================================================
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
      // ignore
    }
  }
  return candidates.find((p) => existsSync(p))
}

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.woff': 'font/woff',
  '.json': 'application/json; charset=utf-8',
  '.ico': 'image/x-icon',
}

function makeDaily(nowMs, countsByDaysAgo) {
  const out = []
  const todayUTC = new Date(nowMs)
  todayUTC.setUTCHours(0, 0, 0, 0)
  for (let i = 13; i >= 0; i--) {
    const d = new Date(todayUTC.getTime() - i * 86400_000)
    out.push({ day: d.toISOString().slice(0, 10), count: countsByDaysAgo[i] ?? 0 })
  }
  return out
}

function createStubGateway(distDir) {
  const nowMs = Date.now()
  const ago = (mins) => new Date(nowMs - mins * 60_000).toISOString()
  // Cross-year timestamp ("YYYY-12-31 12:00") so year-prefixed time width is tested year-round.
  const prevYearEnd = new Date(new Date(nowMs).getFullYear() - 1, 11, 31, 12, 0, 0).toISOString()

  // 15 rich records matching real production density (16806 screenshot scenario),
  // plus cross-year date, corrald_unknown_result, and colliding aliases (busy vs ssh_channels_busy).
  const refusalRecords = [
    { id: 15, at: ago(12), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'agy', agent_version: '1.14.2', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_not_ready', error_code: 'screen_not_ready', error_message: 'the dialog on screen is not ready; look again before answering', parser_version: 2, keys_sent: 0, screen_text: 'Waiting for confirmation...\n❯ 1. Allow\n  2. Deny' },
    { id: 14, at: ago(85), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p2', agent: 'agy', agent_version: '1.14.2', cols: 165, rows: 36, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_changed', error_code: 'screen_changed', error_message: 'the screen changed; look again before answering', parser_version: 2, keys_sent: 0, screen_text: 'Run command?\n❯ 1. Yes\n  2. No' },
    { id: 13, at: ago(160), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'agy', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_changed', error_code: 'screen_changed', error_message: 'the screen changed; look again before answering', parser_version: 2, keys_sent: 0 },
    { id: 12, at: ago(220), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'agy', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_changed', error_code: 'screen_changed', error_message: 'the screen changed; look again before answering', parser_version: 2, keys_sent: 0 },
    { id: 11, at: ago(290), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'agy', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_changed', error_code: 'screen_changed', error_message: 'the screen changed; look again before answering', parser_version: 2, keys_sent: 0 },
    { id: 10, at: ago(380), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'agy', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_changed', error_code: 'screen_changed', error_message: 'the screen changed; look again before answering', parser_version: 2, keys_sent: 0 },
    { id: 9, at: ago(460), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'agy', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'herdr_unavailable', error_code: 'herdr_unavailable', error_message: 'herdr socket unreachable', parser_version: 2, keys_sent: 0 },
    { id: 8, at: ago(1440), user_id: 1, host_id: 101, host_name: '101', pane: 'w2A:p1', agent: 'claude', agent_version: '2.1.346', cols: 150, rows: 37, gate_type: 'herdr', stage: 'pre_submit', reason: 'prompt_content_mismatch', error_code: 'prompt_content_mismatch', error_message: 'card command differed from live prompt', parser_version: 2, keys_sent: 0, screen_text: 'Bash command\n  git status\n❯ 1. Yes\n  2. No' },
    { id: 7, at: ago(2880), user_id: 1, host_id: 101, host_name: '101', pane: 'w2A:p1', agent: 'claude', agent_version: '2.1.346', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'menu_unreadable', error_code: 'menu_unreadable', error_message: 'could not read approval menu', parser_version: 2, keys_sent: 0 },
    { id: 6, at: ago(2940), user_id: 1, host_id: 101, host_name: '101', pane: 'w2A:p1', agent: 'claude', agent_version: '2.1.346', cols: 114, rows: 85, gate_type: 'herdr', stage: 'pre_submit', reason: 'menu_unreadable', error_code: 'menu_unreadable', error_message: 'could not read approval menu', parser_version: 2, keys_sent: 0 },
    { id: 5, at: ago(4320), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'codex', agent_version: '0.168.0', cols: 53, rows: 40, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_changed', error_code: 'screen_changed', error_message: 'the screen changed; look again before answering', parser_version: 2, keys_sent: 0, screen_text: 'Approve command?\n› 1. Yes\n  2. No' },
    { id: 4, at: ago(4440), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'codex', cols: 116, rows: 39, gate_type: 'herdr', stage: 'pre_submit', reason: 'corrald_unknown_result', error_code: 'corrald_unknown_result', error_message: 'daemon connection dropped before ack', parser_version: 2, keys_sent: 0 },
    { id: 3, at: ago(4520), user_id: 1, host_id: 101, host_name: '101', pane: 'w1B:p1', agent: 'codex', cols: 116, rows: 39, gate_type: 'herdr', stage: 'before_enter', reason: 'busy', error_code: 'busy', error_message: 'pane busy', parser_version: 2, keys_sent: 0 },
    { id: 2, at: ago(4680), user_id: 1, host_id: 102, host_name: 'dev-box', pane: 'w3C:p1', agent: 'opencode', cols: 120, rows: 40, gate_type: 'tmux', stage: 'pre_submit', reason: 'ssh_channels_busy', error_code: 'ssh_channels_busy', error_message: 'ssh channel busy', parser_version: 2, keys_sent: 0 },
    { id: 1, at: prevYearEnd, user_id: 1, host_id: 102, host_name: 'dev-box', pane: 'w4D:p1', agent: 'devin', cols: 120, rows: 40, gate_type: 'herdr', stage: 'pre_submit', reason: 'screen_changed', error_code: 'screen_changed', error_message: 'the screen changed; look again before answering', parser_version: 2, keys_sent: 0 },
  ]

  const fallbackRecords = [
    {
      shape_hash: 'a1b2c3d4e5f60718',
      agent: 'claude',
      agent_version: '2.1.346-beta.20261215',
      rule: 'review_bad_tail',
      fail_line: 6,
      fail_index: 5,
      fail_shape: '──── AAAA AAAAAAAA 9999 # AAAAAAAAAAAAAAAAAAAAAAAA ────────────',
      lines: 7,
      first_seen_at: ago(5 * 1440),
      last_seen_at: ago(15),
      hit_count: 127,
      user_count: 4,
      last_user_id: 1,
      last_host_id: 101,
      last_host_name: '101',
      shapes: [
        '←  ☒ AAAA  ☒ AAAA  ✔ AAAAAA  →',
        'AAAAAA AAAA AAAAAAA',
        '  ● AAAAAAAAAAAAAAAA#',
        '❯ 9# AAAAAA AAAAAAA',
        '  9# AAAAAA',
        '──── AAAA AAAAAAAA 9999 # AAAAAAAAAAAAAAAAAAAAAAAA ────────────',
      ],
      daily: makeDaily(nowMs, { 0: 42, 1: 31, 2: 19, 3: 14, 5: 21 }),
    },
    {
      shape_hash: 'b2c3d4e5f6071829',
      agent: 'codex',
      agent_version: '0.168.0',
      rule: 'codex_plan_bad_tail',
      fail_line: 4,
      fail_index: 4,
      fail_shape: 'AAAAA AA AAAAAA · AAA AA AAAAAA · AAAA AA AAAA',
      lines: 5,
      first_seen_at: ago(2 * 1440),
      last_seen_at: ago(180),
      hit_count: 14,
      user_count: 2,
      last_user_id: 1,
      last_host_id: 102,
      last_host_name: 'dev-box',
      shapes: [
        'AAAAAAAAA AAAA AAAA#',
        '› 9# AAA  AAAAAAAAA AAAA AAAA',
        '  9# AA# AAAA AAAAAAAA',
        '────────────────────────────────────────────────────',
        'AAAAA AA AAAAAA · AAA AA AAAAAA · AAAA AA AAAA',
      ],
      daily: makeDaily(nowMs, { 0: 6, 1: 5, 2: 3 }),
    },
    {
      shape_hash: 'c3d4e5f60718293a',
      agent: 'agy',
      agent_version: '1.14.2',
      rule: 'ask_unexpected_after_options',
      fail_line: 3,
      fail_index: 3,
      fail_shape: 'AAAA AAAA AAAA AAAA # AAAAAAAAAA',
      lines: 4,
      first_seen_at: prevYearEnd,
      last_seen_at: ago(420),
      hit_count: 5,
      user_count: 1,
      last_user_id: 1,
      last_host_id: 101,
      last_host_name: '101',
      shapes: [
        '☐ AAAAAA',
        '❯ 9# AAAA AAAA',
        '  9# AAAA AAAA',
        'AAAA AAAA AAAA AAAA # AAAAAAAAAA',
      ],
      daily: makeDaily(nowMs, { 0: 2, 1: 3 }),
    },
  ]

  const state = { lang: 'en', theme: 'light' }
  const sendJSON = (res, status, obj) => {
    res.writeHead(status, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' })
    res.end(JSON.stringify(obj))
  }

  const server = http.createServer((req, res) => {
    const url = new URL(req.url || '/', 'http://127.0.0.1')
    const p = url.pathname

    if (p === '/api/bootstrap') {
      return sendJSON(res, 200, {
        version: '0.2.0-dev',
        instance: 'stub-1',
        setup_needed: false,
        default_language: state.lang,
        forwarding: false,
        code: false,
        upload_max_bytes: 10 << 20,
        recording: false,
        user: { id: 1, username: 'ihainan', display_name: 'ihainan', role: 'admin', has_password: true },
      })
    }
    if (p === '/api/me/settings') {
      return sendJSON(res, 200, { lang: state.lang, theme: state.theme })
    }
    if (p === '/api/admin/users') {
      return sendJSON(res, 200, [{ id: 1, username: 'ihainan', display_name: 'ihainan', role: 'admin', disabled: false }])
    }
    if (p === '/api/admin/audit') return sendJSON(res, 200, [])
    if (p === '/api/admin/reply-refusals' && req.method === 'GET') {
      const fReason = (url.searchParams.get('reason') || '').trim()
      const fHost = (url.searchParams.get('host') || '').trim()
      const fAgent = (url.searchParams.get('agent') || '').trim()
      const byReason = {}
      const hosts = new Set()
      const agents = new Set()
      const filtered = []
      for (const r of refusalRecords) {
        byReason[r.reason] = (byReason[r.reason] || 0) + 1
        hosts.add(r.host_name)
        agents.add(r.agent)
        if (fReason && r.reason !== fReason) continue
        if (fHost && r.host_name !== fHost) continue
        if (fAgent && r.agent !== fAgent) continue
        filtered.push(r)
      }
      return sendJSON(res, 200, {
        records: filtered,
        total: refusalRecords.length,
        dropped: 0,
        by_reason: byReason,
        hosts: [...hosts].sort(),
        agents: [...agents].sort(),
        retention_days: 14,
        retention_hours: 336,
        max_records: 1000,
      })
    }
    if (p === '/api/admin/screen-fallbacks' && req.method === 'GET') {
      const byRule = {}
      const byAgent = {}
      let totalHits = 0
      const summaries = fallbackRecords.map(({ shapes: _s, daily: _d, ...sum }) => {
        totalHits += sum.hit_count
        byRule[sum.rule] = (byRule[sum.rule] || 0) + 1
        byAgent[sum.agent] = (byAgent[sum.agent] || 0) + 1
        return sum
      })
      return sendJSON(res, 200, {
        records: summaries,
        total: fallbackRecords.length,
        total_hits: totalHits,
        by_rule: byRule,
        by_agent: byAgent,
        agents: Object.keys(byAgent).sort(),
        rules: Object.keys(byRule).sort(),
        retention_days: 90,
        max_records: 1000,
      })
    }
    const fbDetail = /^\/api\/admin\/screen-fallbacks\/([0-9a-f]+)$/.exec(p)
    if (fbDetail && req.method === 'GET') {
      const rec = fallbackRecords.find((r) => r.shape_hash === fbDetail[1])
      if (!rec) return sendJSON(res, 404, { error: 'not_found' })
      return sendJSON(res, 200, rec)
    }
    if (p === '/api/hosts' || p === '/api/sessions') return sendJSON(res, 200, [])
    if (p.startsWith('/api/')) return sendJSON(res, 200, {})

    const cleanPath = p === '/' ? 'index.html' : p.replace(/^\/+/, '')
    const candidate = resolve(distDir, cleanPath)
    const filePath = candidate.startsWith(distDir) && existsSync(candidate) && !cleanPath.endsWith('/') ? candidate : join(distDir, 'index.html')
    const ext = extname(filePath)
    res.writeHead(200, { 'Content-Type': MIME[ext] || 'application/octet-stream' })
    res.end(readFileSync(filePath))
  })
  server.on('upgrade', (_req, socket) => {
    try { socket.end('HTTP/1.1 400 Bad Request\r\n\r\n') } catch {}
    socket.destroy()
  })

  return { server, state }
}

async function runBrowserChecks(bin) {
  const distDir = await appDist()
  const gw = createStubGateway(distDir)
  await new Promise((r) => gw.server.listen(0, '127.0.0.1', r))
  const port = gw.server.address().port
  const baseUrl = `http://127.0.0.1:${port}`

  const cacheBase = join(webDir, 'node_modules', '.cache', 'reply-refusals-admin')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  // Spawn Chromium in its own process group so cleanup kills every child process.
  const proc = spawn(
    bin,
    [
      '--headless',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--disable-extensions',
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ],
    { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
  )

  let chromeStderr = ''
  let ws = null
  try {
    const devToolsWs = await new Promise((resolveWs, rejectWs) => {
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${chromeStderr}`)), 60000)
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
    const cdpPort = new URL(devToolsWs).port
    const pageTarget = await waitPageTarget(cdpPort, 20000)
    ws = new WebSocket(pageTarget.webSocketDebuggerUrl)
    await new Promise((resolveOpen, rejectOpen) => {
      ws.addEventListener('open', resolveOpen, { once: true })
      ws.addEventListener('error', (ev) => rejectOpen(new Error(`CDP WS open error: ${ev?.message ?? 'error'}`)), { once: true })
    })

    let msgId = 0
    const pending = new Map()
    const pageErrors = []
    ws.addEventListener('message', (ev) => {
      const data = JSON.parse(String(ev.data))
      if (data.method === 'Runtime.exceptionThrown') {
        const d = data.params?.exceptionDetails
        pageErrors.push(d?.exception?.description || d?.text || 'exception')
      }
      if (data.id && pending.has(data.id)) {
        const { resolve: res, reject: rej } = pending.get(data.id)
        pending.delete(data.id)
        if (data.error) rej(new Error(data.error.message))
        else res(data.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = ++msgId
        pending.set(id, { resolve: res, reject: rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJS = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) {
        throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text || 'JS error')
      }
      return r.result.value
    }
    const waitFor = async (expr, label, timeoutMs = 10000) => {
      const deadline = Date.now() + timeoutMs
      for (;;) {
        try {
          const v = await evalJS(expr)
          if (v) return v
        } catch (err) {
          if (!/navigated|context|destroyed|execution/i.test(String(err?.message || err))) throw err
        }
        if (Date.now() > deadline) throw new Error(`Timed out waiting for: ${label}`)
        await new Promise((r) => setTimeout(r, 60))
      }
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    if (shotDir) mkdirSync(shotDir, { recursive: true })

    await cdp('Page.navigate', { url: `${baseUrl}/` })
    await waitFor(`location.origin === ${JSON.stringify(baseUrl)} && document.readyState === 'complete'`, 'origin ready')

    const openPage = async (width, height, theme, lang, path) => {
      gw.state.theme = theme
      gw.state.lang = lang
      const isMobile = width < 760
      await cdp('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: 2,
        mobile: isMobile,
      })
      await cdp('Emulation.setEmulatedMedia', {
        features: [{ name: 'prefers-color-scheme', value: theme }],
      })
      await evalJS(`(() => {
        localStorage.setItem('corral.theme', ${JSON.stringify(theme)})
        localStorage.setItem('corral.lang', ${JSON.stringify(lang)})
        window.__refNavMarker = 'prev'
      })()`)
      await cdp('Page.navigate', { url: `${baseUrl}${path}` })
      await waitFor(
        `window.__refNavMarker !== 'prev' && document.readyState === 'complete' && !!document.querySelector('main.page')`,
        `loaded ${path} (${width} ${theme} ${lang})`,
      )
      await waitViewportReady(evalJS, width, height, { mobile: isMobile })
    }

    const saveShot = async (name) => {
      if (!shotDir) return
      const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotDir, `${name}.png`), Buffer.from(data, 'base64'))
    }

    const assertZeroOverflow = async (label, width) => {
      const m = await evalJS(`(() => {
        const docOverflow = document.documentElement.scrollWidth - window.innerWidth
        const bodyOverflow = document.body.scrollWidth - window.innerWidth
        const squished = []
        for (const el of document.querySelectorAll('.desk-refusals td, .desk-fallbacks td, .refusal-item .action, .fallback-item .action')) {
          const r = el.getBoundingClientRect()
          const txt = (el.textContent || '').trim()
          if (txt.length >= 4 && r.width > 0 && r.width < 36 && r.height > 60) {
            squished.push({ text: txt.slice(0, 20), w: r.width, h: r.height })
          }
        }
        return { docOverflow, bodyOverflow, squished }
      })()`)
      assert.ok(m.docOverflow <= 1 && m.bodyOverflow <= 1, `${label} (${width}px): horizontal overflow doc=${m.docOverflow} body=${m.bodyOverflow}`)
      assert.equal(m.squished.length, 0, `${label} (${width}px): squished text: ${JSON.stringify(m.squished)}`)
    }

    // =========================================================================
    // 1. Desktop readability & detail drawer checks at 1280px & 1440px (EN & ZH)
    // =========================================================================
    for (const lang of ['en', 'zh-CN']) {
      for (const vp of [
        { w: 1280, h: 860 },
        { w: 1440, h: 900 },
      ]) {
        await openPage(vp.w, vp.h, 'light', lang, '/admin/audit?tab=refusals')
        await waitFor(`document.querySelectorAll('.desk-refusals tbody tr').length === 15`, `refusals rows ${lang} ${vp.w}`)
        // Select record #5 (codex screen_changed, matching 16806)
        await evalJS(`document.querySelector('.desk-refusals tbody tr[data-refusal="5"]').click()`)
        await waitFor(`!!document.querySelector('.desk-aside.refusal-aside')`, `refusal aside ${lang} ${vp.w}`)

        await assertZeroOverflow(`refusals-${lang}-${vp.w}`, vp.w)

        const audit = await evalJS(`(() => {
          const intro = document.querySelector('.refusal-intro')?.textContent?.trim() || ''
          const chips = [...document.querySelectorAll('.refusal-chip')].map((b) => b.textContent.trim())
          const reasonOptions = [...document.querySelectorAll('select[aria-label]')[0].querySelectorAll('option')].map((o) => ({
            value: o.value,
            text: o.textContent.trim(),
          }))
          const rows = [...document.querySelectorAll('.desk-refusals tbody tr')].map((tr) => {
            const spans = [...tr.querySelectorAll('td .desk-ellipsis')].map((s) => ({
              text: s.textContent.trim(),
              sw: Math.ceil(s.scrollWidth),
              cw: Math.floor(s.clientWidth),
              w: Math.round(s.getBoundingClientRect().width),
            }))
            const keysText = tr.querySelector('td.desk-col-ref-keys')?.textContent?.trim() || ''
            return { id: tr.getAttribute('data-refusal'), spans, keysText }
          })
          const aside = document.querySelector('.desk-aside.refusal-aside')
          const asideH2El = aside?.querySelector('h2')
          const asideH2 = asideH2El?.textContent?.trim() || ''
          const asideH2Overflow = asideH2El ? Math.ceil(asideH2El.scrollWidth) - Math.floor(asideH2El.clientWidth) : 0
          const summaryTitle = aside?.querySelector('.refusal-summary-title')?.textContent?.trim() || ''
          const summaryDesc = aside?.querySelector('.refusal-summary-desc')?.textContent?.trim() || ''
          const dlText = aside?.querySelector('.desk-aside-list')?.textContent || ''
          const techDetails = aside?.querySelector('details.refusal-tech')
          const techOpenInitially = techDetails?.open ?? null
          return { intro, chips, reasonOptions, rows, asideH2, asideH2Overflow, summaryTitle, summaryDesc, dlText, techOpenInitially }
        })()`)

        assert.ok(audit.intro.length > 30, `${lang} ${vp.w}: missing plain-language intro`)
        for (const c of audit.chips) {
          assert.ok(!/screen_changed|menu_unreadable|prompt_content_mismatch|screen_not_ready|herdr_unavailable/.test(c), `${lang}: chip leaked raw code: ${c}`)
        }
        // P2-2: Colliding aliases (busy vs ssh_channels_busy) must be disambiguated in select options & chips
        const busyOpt = audit.reasonOptions.find((o) => o.value === 'busy')
        const sshBusyOpt = audit.reasonOptions.find((o) => o.value === 'ssh_channels_busy')
        const scOpt = audit.reasonOptions.find((o) => o.value === 'screen_changed')
        assert.ok(busyOpt && busyOpt.text.includes('(busy)'), `${lang}: busy option must disambiguate collision: ${busyOpt?.text}`)
        assert.ok(sshBusyOpt && sshBusyOpt.text.includes('(ssh_channels_busy)'), `${lang}: ssh_channels_busy option must disambiguate collision: ${sshBusyOpt?.text}`)
        assert.ok(scOpt && !scOpt.text.includes('(screen_changed)'), `${lang}: unique option must stay clean: ${scOpt?.text}`)

        assert.ok(!audit.asideH2.includes('_'), `${lang}: aside heading leaked raw code: ${audit.asideH2}`)
        assert.ok(audit.asideH2Overflow <= 1, `${lang} ${vp.w}: aside heading truncated overflow=${audit.asideH2Overflow}`)
        assert.ok(audit.summaryTitle.length > 0 && audit.summaryDesc.length > 15, `${lang}: summary box incomplete`)
        assert.equal(audit.techOpenInitially, false, `${lang}: technical details must be collapsed by default`)

        if (lang === 'en') {
          assert.ok(audit.dlText.includes('0 (no keys sent)'), `en: Keys sent must clarify no keys sent: ${audit.dlText}`)
          assert.ok(audit.dlText.includes('Codex'), `en: agent must be formatted product name: ${audit.dlText}`)
        } else {
          assert.ok(audit.dlText.includes('0（未发送任何按键）'), `zh-CN: Keys sent must clarify no keys sent: ${audit.dlText}`)
          assert.ok(audit.dlText.includes('Codex'), `zh-CN: agent must be formatted product name: ${audit.dlText}`)
        }

        // Verify zero truncation on Time (including cross-year YYYY-12-31 12:00!), Host, Agent, Stage, and readable Reason width
        let sawCrossYear = false
        for (const [idx, row] of audit.rows.entries()) {
          const cols = row.spans
          // cols: [0]=Time, [1]=Host, [2]=Agent, [3]=Stage, [4]=Reason
          assert.equal(cols.length, 5, `row ${idx} should have 5 ellipsis spans`)
          if (/^\d{4}-12-31 /.test(cols[0].text)) sawCrossYear = true
          assert.ok(cols[0].cw >= 126, `${lang} ${vp.w} row ${idx}: Time cell too narrow for cross-platform year timestamps (cw=${cols[0].cw})`)
          assert.ok(cols[0].sw <= cols[0].cw + 1, `${lang} ${vp.w} row ${idx}: Time truncated "${cols[0].text}" sw=${cols[0].sw} cw=${cols[0].cw}`)
          assert.ok(cols[2].sw <= cols[2].cw + 1, `${lang} ${vp.w} row ${idx}: Agent truncated "${cols[2].text}" sw=${cols[2].sw} cw=${cols[2].cw}`)
          assert.ok(cols[3].sw <= cols[3].cw + 1, `${lang} ${vp.w} row ${idx}: Stage truncated "${cols[3].text}" sw=${cols[3].sw} cw=${cols[3].cw}`)
          assert.ok(!cols[4].text.includes('_'), `${lang} ${vp.w} row ${idx}: Reason leaked raw code "${cols[4].text}"`)
          assert.ok(cols[4].w >= 260, `${lang} ${vp.w} row ${idx}: Reason column too narrow (${cols[4].w}px)`)
          if (row.id === '4') {
            assert.equal(row.keysText, '?', `${lang} ${vp.w}: corrald_unknown_result keys cell must show "?"`)
          }
        }
        assert.equal(sawCrossYear, true, `${lang} ${vp.w}: expected cross-year timestamp row in refusals table`)

        // Expand Technical details and verify raw diagnostic fields are preserved for developers
        await evalJS(`document.querySelector('.desk-aside.refusal-aside details.refusal-tech summary').click()`)
        await waitFor(`document.querySelector('.desk-aside.refusal-aside details.refusal-tech')?.open === true`, 'tech details expanded')
        const techText = await evalJS(`document.querySelector('.desk-aside.refusal-aside details.refusal-tech')?.textContent || ''`)
        assert.ok(techText.includes('screen_changed'), `${lang}: tech details missing raw reason code`)
        assert.ok(techText.includes('w1B:p1'), `${lang}: tech details missing pane ID`)
        assert.ok(techText.includes('herdr'), `${lang}: tech details missing gate`)
        assert.ok(techText.includes('53 × 40'), `${lang}: tech details missing terminal size`)

        // P2-1: Click record #4 (corrald_unknown_result) and verify detail shows Unknown instead of 0 (no keys sent)
        await evalJS(`document.querySelector('.desk-refusals tbody tr[data-refusal="4"]').click()`)
        await waitFor(
          `(document.querySelector('.desk-aside.refusal-aside .desk-aside-list')?.textContent || '').includes(${JSON.stringify(lang === 'en' ? 'Unknown (daemon lost contact before confirming)' : '未知（守护进程在确认前失联）')})`,
          `unknown keys_sent copy for corrald_unknown_result (${lang} ${vp.w})`,
        )

        // P2-5: Verify Terminal fallbacks at 1280px & 1440px (including ask_unexpected_after_options & cross-year first_seen_at)
        await openPage(vp.w, vp.h, 'light', lang, '/admin/audit?tab=fallbacks')
        await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, `fallbacks rows ${lang} ${vp.w}`)
        await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="c3d4e5f60718293a"]').click()`)
        await waitFor(`!!document.querySelector('.desk-aside.fallback-aside .fallback-screen-line')`, `fallback aside ${lang} ${vp.w}`)
        await assertZeroOverflow(`fallbacks-${lang}-${vp.w}`, vp.w)

        const fbAudit = await evalJS(`(() => {
          const ths = [...document.querySelectorAll('.desk-fallbacks thead th')].map((th) => ({
            text: th.textContent.trim(),
            sw: Math.ceil(th.scrollWidth),
            cw: Math.floor(th.clientWidth),
          }))
          const rows = [...document.querySelectorAll('.desk-fallbacks tbody tr')].map((tr) => ({
            cols: [...tr.querySelectorAll('td .desk-ellipsis')].map((s) => ({
              text: s.textContent.trim(),
              sw: Math.ceil(s.scrollWidth),
              cw: Math.floor(s.clientWidth),
            })),
            ver: (() => {
              const v = tr.querySelector('.fallback-agent-ver')
              return v ? { text: v.textContent.trim(), sw: Math.ceil(v.scrollWidth), cw: Math.floor(v.clientWidth) } : null
            })(),
          }))
          const aside = document.querySelector('.desk-aside.fallback-aside')
          const h2 = aside?.querySelector('h2')
          const h2Overflow = h2 ? Math.ceil(h2.scrollWidth) - Math.floor(h2.clientWidth) : 0
          const mainDlText = aside?.querySelector('.fallback-meta-grid')?.textContent || ''
          const tech = aside?.querySelector('details.refusal-tech')
          return { ths, rows, h2Text: h2?.textContent?.trim() || '', h2Overflow, mainDlText, techOpen: tech?.open ?? null }
        })()`)
        for (const th of fbAudit.ths) {
          assert.ok(th.sw <= th.cw + 1, `fallbacks ${lang} ${vp.w}: th truncated "${th.text}" sw=${th.sw} cw=${th.cw}`)
        }
        let fbSawCrossYear = false
        for (const [idx, row] of fbAudit.rows.entries()) {
          const cols = row.cols
          // cols: [0]=Agent name, [1]=Reason, [2]=First seen, [3]=Last seen; row.ver=second-line version
          if (idx === 0) {
            assert.equal(cols[0].text, 'Claude Code', `fallbacks ${lang} ${vp.w}: expected product name on line 1`)
            assert.ok(row.ver && row.ver.text === '2.1.346-beta.20261215', `fallbacks ${lang} ${vp.w}: desktop table should show full beta version on line 2, got ${JSON.stringify(row.ver)}`)
          }
          if (row.ver) {
            assert.ok(row.ver.sw <= row.ver.cw + 1, `fallbacks ${lang} ${vp.w} row ${idx} version overflowed "${row.ver.text}" sw=${row.ver.sw} cw=${row.ver.cw}`)
          }
          if (/^\d{4}-12-31 /.test(cols[2].text)) fbSawCrossYear = true
          assert.ok(cols[2].cw >= 126 && cols[3].cw >= 126, `fallbacks ${lang} ${vp.w} row ${idx}: Time cells too narrow (first=${cols[2].cw}, last=${cols[3].cw})`)
          for (const [cIdx, col] of cols.entries()) {
            assert.ok(col.sw <= col.cw + 1, `fallbacks ${lang} ${vp.w} row ${idx} col ${cIdx} truncated "${col.text}" sw=${col.sw} cw=${col.cw}`)
          }
        }
        assert.equal(fbSawCrossYear, true, `fallbacks ${lang} ${vp.w}: expected cross-year first_seen_at`)
        assert.ok(fbAudit.h2Overflow <= 1, `fallbacks ${lang} ${vp.w}: aside heading truncated "${fbAudit.h2Text}" overflow=${fbAudit.h2Overflow}`)
        assert.equal(fbAudit.techOpen, false, `fallbacks ${lang} ${vp.w}: technical details must be collapsed by default`)
        assert.ok(!fbAudit.mainDlText.includes('ask_unexpected_after_options'), `fallbacks ${lang}: raw rule code must live inside Technical details, not main meta`)
        assert.ok(!fbAudit.mainDlText.includes('c3d4e5f60718293a'), `fallbacks ${lang}: raw shape hash must live inside Technical details, not main meta`)

        await evalJS(`document.querySelector('.desk-aside.fallback-aside details.refusal-tech summary').click()`)
        await waitFor(`document.querySelector('.desk-aside.fallback-aside details.refusal-tech')?.open === true`, 'fallback tech details expanded')
        const fbTechText = await evalJS(`document.querySelector('.desk-aside.fallback-aside details.refusal-tech')?.textContent || ''`)
        assert.ok(fbTechText.includes('ask_unexpected_after_options'), `fallbacks ${lang}: tech details missing rule code`)
        assert.ok(fbTechText.includes('c3d4e5f60718293a'), `fallbacks ${lang}: tech details missing shape hash`)
      }
    }

    // =========================================================================
    // 2. Multi-width × light/dark × zh/en matrix (geometry + optional screenshots)
    // =========================================================================
    const viewports = shotDir
      ? [
          { w: 390, h: 844, tag: '390' },
          { w: 820, h: 1024, tag: '820' },
          { w: 1280, h: 860, tag: '1280' },
          { w: 1440, h: 900, tag: '1440' },
          { w: 2560, h: 1080, tag: '2560' },
        ]
      : [
          { w: 390, h: 844, tag: '390' },
          { w: 820, h: 1024, tag: '820' },
          { w: 1280, h: 860, tag: '1280' },
          { w: 2560, h: 1080, tag: '2560' },
        ]
    const themes = shotDir ? ['light', 'dark'] : ['light']
    const langs = shotDir ? ['zh-CN', 'en'] : ['zh-CN', 'en']

    for (const lang of langs) {
      const langTag = lang === 'zh-CN' ? 'zh' : 'en'
      for (const theme of themes) {
        for (const vp of viewports) {
          // Refusals tab (with detail open!)
          await openPage(vp.w, vp.h, theme, lang, '/admin/audit?tab=refusals')
          if (vp.w >= 1024) {
            await waitFor(`document.querySelectorAll('.desk-refusals tbody tr').length === 15`, `refusals ${langTag} ${vp.tag} ${theme}`)
            await evalJS(`document.querySelector('.desk-refusals tbody tr[data-refusal="5"]').click()`)
            await waitFor(`!!document.querySelector('.desk-aside.refusal-aside')`, `refusal aside ${langTag} ${vp.tag} ${theme}`)
          } else {
            await waitFor(`document.querySelectorAll('.refusal-item').length === 15`, `refusals mobile ${langTag} ${vp.tag} ${theme}`)
            await evalJS(`document.querySelector('.refusal-item[data-refusal="8"] summary').click()`)
            await waitFor(`document.querySelector('.refusal-item[data-refusal="8"]')?.open === true`, `refusal mobile open ${langTag} ${vp.tag} ${theme}`)
          }
          await assertZeroOverflow(`refusals-${langTag}-${vp.tag}-${theme}`, vp.w)
          await saveShot(`refusals-${langTag}-${vp.tag}-${theme}`)

          // Fallbacks tab (with detail open!)
          await openPage(vp.w, vp.h, theme, lang, '/admin/audit?tab=fallbacks')
          if (vp.w >= 1024) {
            await waitFor(`document.querySelectorAll('.desk-fallbacks tbody tr').length === 3`, `fallbacks ${langTag} ${vp.tag} ${theme}`)
            await evalJS(`document.querySelector('.desk-fallbacks tbody tr[data-shape="a1b2c3d4e5f60718"]').click()`)
            await waitFor(`!!document.querySelector('.desk-aside.fallback-aside .fallback-screen-line')`, `fallback aside ${langTag} ${vp.tag} ${theme}`)
          } else {
            await waitFor(`document.querySelectorAll('.fallback-item').length === 3`, `fallbacks mobile ${langTag} ${vp.tag} ${theme}`)
            await evalJS(`document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] summary').click()`)
            await waitFor(`!!document.querySelector('.fallback-item[data-shape="a1b2c3d4e5f60718"] .fallback-screen-line')`, `fallback mobile open ${langTag} ${vp.tag} ${theme}`)
          }
          await assertZeroOverflow(`fallbacks-${langTag}-${vp.tag}-${theme}`, vp.w)
          await saveShot(`fallbacks-${langTag}-${vp.tag}-${theme}`)
        }
      }
    }

    assert.equal(pageErrors.length, 0, `unexpected browser runtime errors: ${pageErrors.join('; ')}`)
    console.log('test-reply-refusals-admin: all unit, behavior, geometry and readability checks passed')
  } finally {
    try { ws?.close() } catch {}
    if (proc.pid && proc.exitCode === null) {
      const exited = new Promise((r) => proc.once('exit', r))
      try { process.kill(-proc.pid, 'SIGKILL') } catch {}
      try { proc.kill('SIGKILL') } catch {}
      await Promise.race([exited, new Promise((r) => setTimeout(r, 2000))])
    }
    try { gw.server.close() } catch {}
    try { rmSync(userDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }) } catch {}
  }
}

const chromeBin = findChromium()
if (!chromeBin || typeof WebSocket === 'undefined') {
  if (shotDir) {
    throw new Error('headless Chromium and global WebSocket are required when REFUSAL_SHOT_DIR is set')
  }
  console.log('test-reply-refusals-admin: unit checks passed (SKIP browser checks: requires headless Chromium + WebSocket)')
  process.exit(0)
}

await runBrowserChecks(chromeBin)
