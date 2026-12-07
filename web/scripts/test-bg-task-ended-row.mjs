import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function loadTs(rel) {
  const srcPath = fileURLToPath(new URL(rel, import.meta.url))
  const src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

if (typeof globalThis.navigator === 'undefined') {
  Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true })
}
const i18n = await loadTs('../src/i18n.ts')
const fmt = await loadTs('../src/terminal/bgTaskFormat.ts')
const { bgTaskState, formatRunningDuration, formatBgTaskTime, formatBgTaskTipTime } = fmt

const MIN = 60 * 1000
const HOUR = 60 * MIN
const DAY = 24 * HOUR
const NOW = Date.parse('2026-12-03T12:00:00.000Z')

const durZh = (ms) => {
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s} 秒`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m} 分`
  return `${Math.floor(m / 60)} 时 ${m % 60} 分`
}
const durEn = (ms) => {
  const s = Math.floor(ms / 1000)
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}m`
  return `${Math.floor(m / 60)}h ${m % 60}m`
}

// 1. State classification: live, done (normal/stopped/code=0), failed (status=failed or non-zero code)
{
  assert.equal(bgTaskState({ live: true }), 'live')
  assert.equal(bgTaskState({}), 'live')
  assert.equal(bgTaskState({ live: false }), 'done')
  assert.equal(bgTaskState({ live: false, status: 'done', code: 0 }), 'done')
  assert.equal(bgTaskState({ live: false, status: 'stopped' }), 'done')
  assert.equal(bgTaskState({ live: false, status: 'failed' }), 'failed')
  assert.equal(bgTaskState({ live: false, code: 1 }), 'failed')
  assert.equal(bgTaskState({ live: false, status: 'done', code: 2 }), 'failed')
  // Live task ignores stale code/status
  assert.equal(bgTaskState({ live: true, status: 'failed', code: 2 }), 'live')
}

// 2. Chinese (zh-CN) formatting: running, just ended, minutes/hours/days ago, failed, missing timestamp
{
  i18n.setLang('zh-CN')
  const t = i18n.t

  // Running keeps existing duration style unchanged
  assert.equal(formatRunningDuration(20_000, t), '不到 1 分')
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - 20_000 }, NOW, t), {
    state: 'live',
    text: '不到 1 分',
    compactText: '不到 1 分',
  })
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - 32 * MIN }, NOW, t), {
    state: 'live',
    text: '32 分',
    compactText: '32 分',
  })
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - (2 * HOUR + 15 * MIN) }, NOW, t), {
    state: 'live',
    text: '2 时 15 分',
    compactText: '2 时 15 分',
  })
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - 3 * DAY }, NOW, t), {
    state: 'live',
    text: '3 天',
    compactText: '3 天',
  })

  // Just ended (< 1 min, plus slight future clock skew)
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW - 15_000 }, NOW, t), {
    state: 'done',
    text: '刚刚结束',
    compactText: '刚刚结束',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW + 5_000 }, NOW, t), {
    state: 'done',
    text: '刚刚结束',
    compactText: '刚刚结束',
    exitCodeText: undefined,
  })

  // Ended 32m ago, 2h ago, and long ago (5d ago)
  assert.deepEqual(formatBgTaskTime({ live: false, since: NOW - 35 * MIN, endedAt: NOW - 32 * MIN }, NOW, t), {
    state: 'done',
    text: '32 分钟前结束',
    compactText: '32 分钟前',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW - 2 * HOUR }, NOW, t), {
    state: 'done',
    text: '2 小时前结束',
    compactText: '2 小时前',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW - 5 * DAY }, NOW, t), {
    state: 'done',
    text: '5 天前结束',
    compactText: '5 天前',
    exitCodeText: undefined,
  })

  // Failed: just failed, 32m ago with exit code, 3h ago without exit code, long ago
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', code: 1, endedAt: NOW - 10_000 }, NOW, t), {
    state: 'failed',
    text: '刚刚失败',
    compactText: '刚刚失败',
    exitCodeText: '退出码 1',
  })
  assert.deepEqual(formatBgTaskTime({ live: false, code: 2, endedAt: NOW - 32 * MIN }, NOW, t), {
    state: 'failed',
    text: '32 分钟前失败',
    compactText: '32 分钟前',
    exitCodeText: '退出码 2',
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', endedAt: NOW - 3 * HOUR }, NOW, t), {
    state: 'failed',
    text: '3 小时前失败',
    compactText: '3 小时前',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', code: 137, endedAt: NOW - 4 * DAY }, NOW, t), {
    state: 'failed',
    text: '4 天前失败',
    compactText: '4 天前',
    exitCodeText: '退出码 137',
  })

  // Missing endedAt (even when since is set hours earlier) must NOT treat start time as end time
  assert.deepEqual(formatBgTaskTime({ live: false }, NOW, t), {
    state: 'done',
    text: '已结束',
    compactText: '已结束',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, since: NOW - 2 * HOUR }, NOW, t), {
    state: 'done',
    text: '已结束',
    compactText: '已结束',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', code: 127 }, NOW, t), {
    state: 'failed',
    text: '已失败',
    compactText: '已失败',
    exitCodeText: '退出码 127',
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', code: 2, since: NOW - 2 * HOUR }, NOW, t), {
    state: 'failed',
    text: '已失败',
    compactText: '已失败',
    exitCodeText: '退出码 2',
  })

  // Hover tooltip summaries (zh-CN)
  assert.equal(formatBgTaskTipTime({ live: true, since: NOW - 32 * MIN }, NOW, t, durZh), '已运行 32 分')
  assert.equal(
    formatBgTaskTipTime({ live: false, since: NOW - 33 * MIN, endedAt: NOW - 32 * MIN }, NOW, t, durZh),
    '32 分钟前结束 · 用时 1 分',
  )
  assert.equal(
    formatBgTaskTipTime({ live: false, status: 'failed', code: 2, since: NOW - 32 * MIN - 12_000, endedAt: NOW - 32 * MIN }, NOW, t, durZh),
    '32 分钟前失败 · 退出码 2 · 用时 12 秒',
  )
  // Missing endedAt in tooltip: no fabricated relative time or duration
  assert.equal(formatBgTaskTipTime({ live: false, since: NOW - 2 * HOUR }, NOW, t, durZh), '已结束')
  assert.equal(formatBgTaskTipTime({ live: false, status: 'failed', since: NOW - 2 * HOUR }, NOW, t, durZh), '已失败')
  assert.equal(formatBgTaskTipTime({ live: false, status: 'failed', code: 2, since: NOW - 2 * HOUR }, NOW, t, durZh), '已失败 · 退出码 2')
}

// 3. English (en) formatting: running, just ended, minutes/hours/days ago, failed, tooltips
{
  i18n.setLang('en')
  const t = i18n.t

  // Running keeps existing duration style unchanged
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - 20_000 }, NOW, t), {
    state: 'live',
    text: '<1m',
    compactText: '<1m',
  })
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - 32 * MIN }, NOW, t), {
    state: 'live',
    text: '32m',
    compactText: '32m',
  })
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - (2 * HOUR + 5 * MIN) }, NOW, t), {
    state: 'live',
    text: '2h 5m',
    compactText: '2h 5m',
  })
  assert.deepEqual(formatBgTaskTime({ live: true, since: NOW - 3 * DAY }, NOW, t), {
    state: 'live',
    text: '3d',
    compactText: '3d',
  })

  // Just ended, 32m ago, 2h ago, 5d ago
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW - 15_000 }, NOW, t), {
    state: 'done',
    text: 'ended just now',
    compactText: 'ended now',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW - 32 * MIN }, NOW, t), {
    state: 'done',
    text: 'ended 32m ago',
    compactText: '32m ago',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW - 2 * HOUR }, NOW, t), {
    state: 'done',
    text: 'ended 2h ago',
    compactText: '2h ago',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, endedAt: NOW - 5 * DAY }, NOW, t), {
    state: 'done',
    text: 'ended 5d ago',
    compactText: '5d ago',
    exitCodeText: undefined,
  })

  // Failed
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', code: 1, endedAt: NOW - 5_000 }, NOW, t), {
    state: 'failed',
    text: 'failed just now',
    compactText: 'failed now',
    exitCodeText: 'exit 1',
  })
  assert.deepEqual(formatBgTaskTime({ live: false, code: 2, endedAt: NOW - 32 * MIN }, NOW, t), {
    state: 'failed',
    text: 'failed 32m ago',
    compactText: '32m ago',
    exitCodeText: 'exit 2',
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', endedAt: NOW - 2 * HOUR }, NOW, t), {
    state: 'failed',
    text: 'failed 2h ago',
    compactText: '2h ago',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', endedAt: NOW - 7 * DAY }, NOW, t), {
    state: 'failed',
    text: 'failed 7d ago',
    compactText: '7d ago',
    exitCodeText: undefined,
  })

  // Missing endedAt (even when since is set hours earlier) falls back to Ended / Failed without elapsed time
  assert.deepEqual(formatBgTaskTime({ live: false }, NOW, t), {
    state: 'done',
    text: 'Ended',
    compactText: 'Ended',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, since: NOW - 2 * HOUR }, NOW, t), {
    state: 'done',
    text: 'Ended',
    compactText: 'Ended',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed' }, NOW, t), {
    state: 'failed',
    text: 'Failed',
    compactText: 'Failed',
    exitCodeText: undefined,
  })
  assert.deepEqual(formatBgTaskTime({ live: false, status: 'failed', code: 2, since: NOW - 2 * HOUR }, NOW, t), {
    state: 'failed',
    text: 'Failed',
    compactText: 'Failed',
    exitCodeText: 'exit 2',
  })

  // Hover tooltip summaries (en)
  assert.equal(formatBgTaskTipTime({ live: true, since: NOW - 32 * MIN }, NOW, t, durEn), 'running for 32m')
  assert.equal(
    formatBgTaskTipTime({ live: false, since: NOW - 33 * MIN, endedAt: NOW - 32 * MIN }, NOW, t, durEn),
    'ended 32m ago · took 1m',
  )
  assert.equal(
    formatBgTaskTipTime({ live: false, status: 'failed', code: 2, since: NOW - 32 * MIN - 12_000, endedAt: NOW - 32 * MIN }, NOW, t, durEn),
    'failed 32m ago · exit 2 · took 12s',
  )
  // Missing endedAt in tooltip: no fabricated relative time or duration
  assert.equal(formatBgTaskTipTime({ live: false, since: NOW - 2 * HOUR }, NOW, t, durEn), 'Ended')
  assert.equal(formatBgTaskTipTime({ live: false, status: 'failed', since: NOW - 2 * HOUR }, NOW, t, durEn), 'Failed')
  assert.equal(formatBgTaskTipTime({ live: false, status: 'failed', code: 2, since: NOW - 2 * HOUR }, NOW, t, durEn), 'Failed · exit 2')
}

// 4. i18n parity & UI wiring guards
{
  const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
  const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
  const iconsSrc = readFileSync(fileURLToPath(new URL('../src/terminal/agentIcons.tsx', import.meta.url)), 'utf8')
  const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

  for (const key of [
    'convo.bgTasks.ended.now',
    'convo.bgTasks.ended.m',
    'convo.bgTasks.ended.h',
    'convo.bgTasks.ended.d',
    'convo.bgTasks.endedShort.now',
    'convo.bgTasks.endedShort.m',
    'convo.bgTasks.endedShort.h',
    'convo.bgTasks.endedShort.d',
    'convo.bgTasks.failed',
    'convo.bgTasks.failed.now',
    'convo.bgTasks.failed.m',
    'convo.bgTasks.failed.h',
    'convo.bgTasks.failed.d',
    'convo.bgTasks.failedShort.now',
  ]) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n.ts must define ${key} in both zh and en`)
  }

  assert.ok(iconsSrc.includes('export function AgentIconBadge'), 'AgentIconBadge must be exported from agentIcons.tsx')
  assert.ok(convoSrc.includes('formatBgTaskTime(x, now, t)'), 'AgentList task rows must use shared formatBgTaskTime')
  assert.ok(convoSrc.includes('formatBgTaskTipTime(x, now, t, duration)'), 'Hover tooltip must use shared formatBgTaskTipTime')
  assert.ok(cssSrc.includes('.convo-list-row.is-child.is-ended .convo-list-title'), 'ended child row title must use muted styling')
  assert.ok(cssSrc.includes('.agent-icon-badge.is-done') && cssSrc.includes('.agent-icon-badge.is-failed'), 'icon corner badges for done and failed must be styled')

  // Narrow-column accessibility guard: .convo-when-full must stay in the accessibility tree (visually hidden, NOT display: none)
  const narrowRule = /@container\s+task-row\s*\(max-width:\s*235px\)\s*\{([\s\S]*?)\n\}/m.exec(cssSrc)
  assert.ok(narrowRule, 'terminal.css must define @container task-row (max-width: 235px)')
  const fullBlock = /\.convo-when-full\s*\{([^}]*)\}/.exec(narrowRule[1])
  assert.ok(fullBlock, '@container task-row must style .convo-when-full')
  assert.ok(!/display\s*:\s*none/.test(fullBlock[1]), '.convo-when-full must NOT use display: none in narrow columns (breaks screen readers)')
  assert.ok(/position\s*:\s*absolute/.test(fullBlock[1]) && /clip\s*:\s*rect\(0,\s*0,\s*0,\s*0\)/.test(fullBlock[1]), '.convo-when-full must stay visually hidden for screen readers in narrow columns')
}

console.log('test-bg-task-ended-row: ok')
