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
const { formatReceiptText, mergeApprovalReceipts, mergeApprovalReceiptList } = await import(receiptLogicUrl)

const devinPermSrc = readRel('../src/terminal/devinPermLogic.ts')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace(/from '\.\/approvalReceiptLogic'/g, `from '${receiptLogicUrl}'`)
  .replace(/from '\.\/conversation'/g, `from '${convUrl}'`)
const devinPermUrl = transpileSrc(devinPermSrc)
const {
  isDevinPermissionRequest,
  stripDevinRejectMarker,
  devinPermDeadlineMs,
  resolveDevinPermDeadlineMs,
  resetDevinPermDeadlineCacheForTest,
  createDevinTransientNotice,
  isDevinTransientNoticeActive,
  DEVIN_TRANSIENT_NOTICE_TTL_MS,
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

// 4. Round-2 regression tests (Group 8: P2-08, P2-09, P3-01):
// 4a. P2-09: input_mismatch has HIGHEST priority even over delivery_unknown / delivery_failed!
assert.equal(
  formatDevinReceiptText(
    { verdict: 'delivery_unknown', choice_label: 'input_mismatch', choice_key: 'input_mismatch', username: '', created_at: now },
    tZh,
  ),
  '执行内容与审批时不同',
)
assert.equal(
  formatDevinReceiptText(
    { verdict: 'delivery_failed', choice_label: 'input_mismatch', choice_key: 'input_mismatch', username: '', created_at: now },
    tZh,
  ),
  '执行内容与审批时不同',
)

// 4b. P2-09: Out-of-order stale POST delivery_unknown MUST NOT overwrite newer WS allow_delivered:completed!
const wsCompleted = {
  id: 10,
  session_id: 's1',
  pane: 'p1',
  agent_session: 'dv-1',
  instance_id: 'req-r2-1',
  choice_label: 'allow_delivered:completed',
  choice_key: 'completed',
  username: '',
  created_at: now,
  evidence_source: 'devin_hook',
  verdict: 'allow_delivered',
  receipt_version: 6000001020,
}
const stalePostUnknown = {
  id: 10,
  session_id: 's1',
  pane: 'p1',
  agent_session: 'dv-1',
  instance_id: 'req-r2-1',
  choice_label: 'delivery_unknown',
  choice_key: 'delivery_unknown',
  username: '',
  created_at: now,
  evidence_source: 'devin_hook',
  verdict: 'delivery_unknown',
  receipt_version: 1000001000,
}
let merged = mergeApprovalReceipts([], wsCompleted)
merged = mergeApprovalReceipts(merged, stalePostUnknown)
assert.equal(merged.length, 1)
assert.equal(merged[0].choice_label, 'allow_delivered:completed', 'stale POST delivery_unknown must not downgrade WS completed receipt')

// 4c. P2-09: Stale historical GET batch MUST NOT overwrite newer WS receipt!
const wsMismatch = {
  ...wsCompleted,
  choice_label: 'input_mismatch',
  choice_key: 'input_mismatch',
  verdict: 'input_mismatch',
  receipt_version: 9000001050,
}
merged = mergeApprovalReceipts(merged, wsMismatch)
merged = mergeApprovalReceiptList(merged, [stalePostUnknown, wsCompleted])
assert.equal(merged.length, 1)
assert.equal(merged[0].verdict, 'input_mismatch', 'historical GET must not downgrade WS input_mismatch')

// 4d. P2-08: Remounting DevinPermissionCard with stale remaining_ms NEVER extends initial 600s deadline!
resetDevinPermDeadlineCacheForTest()
const reqWithRem = {
  ...devinReq,
  id: 'req-remount-1',
  remaining_ms: 600_000,
}
const firstDeadline = resolveDevinPermDeadlineMs(reqWithRem, 1_000_000)
assert.equal(firstDeadline, 1_600_000)
const remountDeadline = resolveDevinPermDeadlineMs(reqWithRem, 1_200_000)
assert.equal(remountDeadline, 1_600_000, 'remounting card must not extend countdown')

// 5. Round-3 §17: Strictly monotonic receipt_version — equal revision MUST NOT overwrite existing receipt!
const wsFailedRev5 = {
  id: 20,
  session_id: 's1',
  pane: 'p1',
  agent_session: 'dv-1',
  instance_id: 'req-r3-17',
  choice_label: 'allow_delivered:failed:2',
  choice_key: 'failed',
  username: '',
  created_at: now,
  evidence_source: 'devin_hook',
  verdict: 'allow_delivered',
  receipt_version: 5,
}
const staleCompletedSameRev5 = {
  ...wsFailedRev5,
  choice_label: 'allow_delivered:completed',
  choice_key: 'completed',
  receipt_version: 5,
}
let mergedR3 = mergeApprovalReceipts([], wsFailedRev5)
mergedR3 = mergeApprovalReceipts(mergedR3, staleCompletedSameRev5)
assert.equal(mergedR3.length, 1)
assert.equal(
  mergedR3[0].choice_label,
  'allow_delivered:failed:2',
  'equal receipt_version must NOT overwrite newer existing receipt',
)
mergedR3 = mergeApprovalReceiptList(mergedR3, [staleCompletedSameRev5])
assert.equal(
  mergedR3[0].choice_label,
  'allow_delivered:failed:2',
  'historical GET batch with equal receipt_version must NOT overwrite existing receipt',
)
// Strictly newer DB revision (rev=6, e.g. state_conflict -> allow_delivered:unknown) DOES replace rev=5!
const wsConflictRev6 = {
  ...wsFailedRev5,
  choice_label: 'allow_delivered:unknown',
  choice_key: 'unknown',
  receipt_version: 6,
}
mergedR3 = mergeApprovalReceipts(mergedR3, wsConflictRev6)
assert.equal(
  mergedR3[0].choice_label,
  'allow_delivered:unknown',
  'strictly higher DB revision (6 > 5) must replace existing receipt',
)
const tighterDeadline = resolveDevinPermDeadlineMs({ ...reqWithRem, remaining_ms: 350_000 }, 1_200_000)
assert.equal(tighterDeadline, 1_550_000)

// 4e. P3-01: Parent-held transient notice survives card unmount for timeout / release / circuit_breaker.
const notice = createDevinTransientNotice('s1 p1', 'req-timeout-1', 'circuit_breaker', 2_000_000)
assert.ok(notice)
assert.equal(isDevinTransientNoticeActive(notice, 's1 p1', 2_010_000), true)
assert.equal(isDevinTransientNoticeActive(notice, 's1 p2', 2_010_000), false)
assert.equal(isDevinTransientNoticeActive(notice, 's1 p1', 2_000_000 + DEVIN_TRANSIENT_NOTICE_TTL_MS + 1), false)
assert.equal(createDevinTransientNotice('s1 p1', 'req-ok', 'corral', 2_000_000), null)

console.log('test-devin-approval.mjs: ALL PASS')
