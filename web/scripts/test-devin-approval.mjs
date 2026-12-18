import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

function transpileSrc(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

function readRel(relPath) {
  return readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
}

// Stub browser globals so i18n.ts loads cleanly under Node.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const i18nUrl = transpileSrc(readRel('../src/i18n.ts'))
const i18n = await import(i18nUrl)

const devinHookLogicUrl = transpileSrc(readRel('../src/terminal/devinHookLogic.ts'))
const { deriveDevinHookRowModel } = await import(devinHookLogicUrl)

const convUrl = transpileSrc(readRel('../src/terminal/conversation.ts'))
const pushUrl = transpileSrc(readRel('../src/terminal/pushEventsLogic.ts'))

const receiptLogicSrc = readRel('../src/terminal/approvalReceiptLogic.ts')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace(/from '\.\/pushEventsLogic'/g, `from '${pushUrl}'`)
const receiptLogicUrl = transpileSrc(receiptLogicSrc)
const { formatReceiptText } = await import(receiptLogicUrl)

const devinPermSrc = readRel('../src/terminal/devinPermLogic.ts')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace(/from '\.\/approvalReceiptLogic'/g, `from '${receiptLogicUrl}'`)
  .replace(/from '\.\/conversation'/g, `from '${convUrl}'`)
const devinPermUrl = transpileSrc(devinPermSrc)
const {
  isDevinPermissionRequest,
  stripDevinRejectMarker,
  devinPermDeadlineMs,
  isDevinReceipt,
  formatDevinReceiptText,
  formatDevinOutcomeText,
} = await import(devinPermUrl)

const tZh = (key, vars) => {
  i18n.setLang('zh-CN')
  return i18n.t(key, vars)
}
const tEn = (key, vars) => {
  i18n.setLang('en')
  return i18n.t(key, vars)
}

// 1. Host toggle row model & safety states
const baseHostInfo = {
  enabled: false,
  state: 'off',
  file: '~/.config/devin/config.json',
  seen: 'none',
  corrald_supported: true,
  devin_version: '3000.17.20',
  version_whitelisted: true,
  admission_allowed: true,
  allow_permitted: true,
  has_orca_hook: true,
  has_other_permission_hooks: false,
  circuit_broken: false,
}
assert.equal(deriveDevinHookRowModel(null).statusKind, 'loading')
assert.equal(deriveDevinHookRowModel(baseHostInfo).statusKind, 'off')
assert.equal(deriveDevinHookRowModel(baseHostInfo).canToggleOn, true)
assert.equal(deriveDevinHookRowModel({ ...baseHostInfo, cannot: 'invalid' }).statusKind, 'invalid_config')
assert.equal(deriveDevinHookRowModel({ ...baseHostInfo, cannot: 'invalid' }).canToggleOn, false)
assert.equal(deriveDevinHookRowModel({ ...baseHostInfo, corrald_supported: false }).statusKind, 'corrald_required')
assert.equal(
  deriveDevinHookRowModel({ ...baseHostInfo, enabled: true, state: 'on', circuit_broken: true }).statusKind,
  'circuit_broken',
)
assert.equal(
  deriveDevinHookRowModel({ ...baseHostInfo, enabled: true, state: 'on', circuit_broken: true }).canResetBreaker,
  true,
)
assert.equal(
  deriveDevinHookRowModel({ ...baseHostInfo, enabled: true, state: 'on', has_other_permission_hooks: true, allow_permitted: false }).statusKind,
  'on_allow_disabled',
)
assert.equal(
  deriveDevinHookRowModel({
    ...baseHostInfo,
    enabled: true,
    state: 'on',
    version_whitelisted: false,
    admission_allowed: false,
    admission_reason: 'version_not_whitelisted',
  }).statusKind,
  'version_unsupported',
)
assert.equal(
  deriveDevinHookRowModel({
    ...baseHostInfo,
    enabled: true,
    state: 'on',
    admission_allowed: false,
    admission_reason: 'capability_degraded',
  }).statusKind,
  'capability_degraded',
)

// 2. Devin permission card helpers
const devinReq = {
  id: 'req-dv-1',
  agent_kind: 'devin',
  tool_name: 'exec',
  tool_use_id: 'call_123',
  tool_input: { command: 'ls -la' },
  created_at_ms: 1_000_000,
  web_submit_deadline_ms: 1_600_000,
  expires_at_ms: 1_630_000,
  allow_disabled: true,
}
assert.equal(isDevinPermissionRequest(devinReq), true)
assert.equal(isDevinPermissionRequest({ ...devinReq, agent_kind: 'claude' }), false)
assert.equal(devinPermDeadlineMs(devinReq, 1_000_000), 1_600_000)

// Reject marker stripping (never expose [corral:<hex>] to user!)
assert.equal(
  stripDevinRejectMarker('Not allowed [corral:0123456789abcdef0123456789abcdef]'),
  'Not allowed',
)
assert.equal(
  stripDevinRejectMarker('Tool execution was rejected: Forbidden [corral:abcdef0123456789abcdef0123456789]'),
  'Tool execution was rejected: Forbidden',
)

// Timeout / release wording (v5 §2 & task §3: never claims "已交回终端")
assert.equal(
  formatDevinOutcomeText({ reason: 'timeout' }, tZh),
  '网页审批已超时，后续由 Devin 处理',
)
assert.equal(
  formatDevinOutcomeText({ reason: 'to_terminal' }, tZh),
  '网页审批已超时，后续由 Devin 处理',
)
assert.ok(formatDevinOutcomeText({ reason: 'timeout' }, tEn).toLowerCase().includes('timed out'))

// 3. Receipt wording matrix (v5 §2 & §5) via both formatDevinReceiptText & formatReceiptText
const now = Date.now()

// 3a. Web reject matched in sessions.db -> 已拒绝（网页）(with actor when present)
assert.equal(
  isDevinReceipt({ evidence_source: 'devin_hook', verdict: 'rejected_web' }),
  true,
)
const rejWebNoUserZh = formatReceiptText(
  { evidence_source: 'devin_hook', verdict: 'rejected_web', choice_label: 'rejected_web', username: '', created_at: now },
  now,
  tZh,
)
assert.equal(rejWebNoUserZh, '已拒绝（网页）')
const rejWebZh = formatReceiptText(
  { evidence_source: 'devin_hook', verdict: 'rejected_web', choice_label: 'rejected_web', username: 'alice', created_at: now },
  now,
  tZh,
)
assert.equal(rejWebZh, '已拒绝（网页，alice）')

// 3b. Web reject delivered but NOT matched in sessions.db -> 拒绝决定已送出 (unattributed)
const rejSentZh = formatReceiptText(
  { evidence_source: 'devin_hook', verdict: 'deny_delivered', choice_label: 'deny_delivered', username: '', created_at: now },
  now,
  tZh,
)
assert.equal(rejSentZh, '拒绝决定已送出')

// 3c. Web allow + completed -> 允许决定已送出 · 执行完成 (never attributed to web operator!)
const allowDoneZh = formatReceiptText(
  { evidence_source: 'devin_hook', verdict: 'allow_delivered', choice_label: 'allow_delivered:completed', username: '', created_at: now },
  now,
  tZh,
)
assert.equal(allowDoneZh, '允许决定已送出 · 执行完成')

// 3d. Web allow + failed (exit code 2) -> 允许决定已送出 · 执行失败（退出码 2）
const allowFailZh = formatReceiptText(
  { evidence_source: 'devin_hook', verdict: 'allow_delivered', choice_label: 'allow_delivered:failed:2', username: '', created_at: now },
  now,
  tZh,
)
assert.equal(allowFailZh, '允许决定已送出 · 执行失败（退出码 2）')

// 3e. Web allow + background -> 允许决定已送出 · 已在后台启动
const allowBgZh = formatReceiptText(
  { evidence_source: 'devin_hook', verdict: 'allow_delivered', choice_label: 'allow_delivered:background', username: '', created_at: now },
  now,
  tZh,
)
assert.equal(allowBgZh, '允许决定已送出 · 已在后台启动')

// 3f. PostToolUse tool_input mismatch -> 执行内容与审批时不同
const mismatchZh = formatDevinReceiptText(
  { verdict: 'allow_delivered', choice_label: 'input_mismatch', choice_key: 'input_mismatch', username: '', created_at: now },
  tZh,
)
assert.equal(mismatchZh, '执行内容与审批时不同')

// 3g. Delivery failed & unknown
assert.equal(
  formatDevinReceiptText({ verdict: 'delivery_failed', choice_label: 'delivery_failed', username: '', created_at: now }, tZh),
  '未送达，请在终端核对',
)

console.log('test-devin-approval.mjs: ALL PASS')
