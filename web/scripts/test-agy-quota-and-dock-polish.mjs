import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function toDataUrl(tsSource) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

async function loadTS(rel, patch = (s) => s) {
  return import(toDataUrl(patch(readSrc(rel))))
}

// 1. Load pure modules
const { readAgyQuotaLimitDialog } = await loadTS('../src/terminal/agyQuotaDialog.ts')
const { formatTasksSummary } = await loadTS('../src/terminal/bgTaskFormat.ts', (s) =>
  s.replace(/^import type .*\n/gm, ''),
)
const {
  hasActiveInlineRecoveryCard,
  isPreSubmitTypedSendError,
  shouldClearModelSwitchError,
  shouldClearSendError,
} = await loadTS(
  '../src/terminal/uxStaleTransitions.ts',
  (s) => s.replace(/^import type .*\n/gm, ''),
)

// Load i18n zh/en tables to verify real localized output for conversationSend & bgTaskFormat
if (typeof globalThis.navigator === 'undefined') {
  globalThis.navigator = { language: 'en', platform: 'Linux' }
}
const i18nRaw = readSrc('../src/i18n.ts')
function parseI18nTables(raw) {
  const zh = new Map()
  const en = new Map()
  let mode = null
  for (const l of raw.split('\n')) {
    if (/^const zh\s*=/.test(l)) mode = 'zh'
    else if (/^const en\s*[:=]/.test(l)) mode = 'en'
    else if (/^\}\s*$/.test(l)) mode = null
    const m = /^\s*'([^']+)':\s*(['"])(.*)\2,?\s*$/.exec(l)
    if (m && mode) (mode === 'zh' ? zh : en).set(m[1], m[3].replace(/\\'/g, "'").replace(/\\"/g, '"'))
  }
  return { zh, en }
}
const { zh, en } = parseI18nTables(i18nRaw)
const mkT = (table) => (key, params) => {
  let s = table.get(key)
  assert.ok(s !== undefined, `missing i18n key ${key}`)
  if (params) {
    for (const [k, v] of Object.entries(params)) s = s.replaceAll(`{${k}}`, String(v))
  }
  return s
}
const tZh = mkT(zh)
const tEn = mkT(en)

// Load conversationSend.ts with lightweight stubs for api / i18n / local helpers
const stubApiUrl = toDataUrl(`
export class ApiError extends Error {
  constructor(code, message = '', extra = {}) {
    super(message || code)
    this.code = code
    this.extra = extra
  }
}
export const api = async () => ({})
export const errorText = (e) => (e instanceof Error ? e.message : String(e))
`)
const stubI18nEnUrl = toDataUrl(`
const table = ${JSON.stringify(Object.fromEntries(en))}
export const t = (k, p) => {
  let s = table[k] ?? k
  if (p) for (const [kk, vv] of Object.entries(p)) s = s.replaceAll('{' + kk + '}', String(vv))
  return s
}
`)
const stubNoopUrl = toDataUrl(`
export const isCorraldUnknownResult = () => false
export const ATTACH_LABEL = 'img'
export const isPaneOwnershipErrorCode = () => false
export const expandForClaudeNormalized = (s) => s
export const expandPastesNormalized = (s) => s
export const unsendable = () => null
export const MAX_SEND_TEXT = 102400
export const normalizeSendText = (s) => s
export const viewRefusal = () => ''
`)
const { ApiError } = await import(stubApiUrl)
const { describeConversationRefusal } = await loadTS('../src/terminal/conversationSend.ts', (s) =>
  s
    .replace(/'\.\.\/api'/g, JSON.stringify(stubApiUrl))
    .replace(/'\.\.\/i18n'/g, JSON.stringify(stubI18nEnUrl))
    .replace(/'\.\.\/corraldLogic'/g, JSON.stringify(stubNoopUrl))
    .replace(/'\.\/attach'/g, JSON.stringify(stubNoopUrl))
    .replace(/'\.\/busyCode'/g, JSON.stringify(stubNoopUrl))
    .replace(/'\.\/drafts'/g, JSON.stringify(stubNoopUrl))
    .replace(/'\.\/sendText'/g, JSON.stringify(stubNoopUrl))
    .replace(/'\.\/sendView'/g, JSON.stringify(stubNoopUrl))
    .replace(/^import type .*\n/gm, ''),
)

// ============================================================================
// 1. readAgyQuotaLimitDialog — positive & negative cases
// ============================================================================
{
  // 1a. Google AI Ultra, cursor on option 1 (Add AI credits), trailing status bar
  const ultraOpt0 = [
    'Some previous terminal output...',
    '────────────────────────────────────────────────────',
    'Antigravity CLI  quota limit reached',
    'Quota limit reached  (Google AI Ultra)',
    'You are subscribed to the best Google AI plan.',
    '',
    '> Add AI credits',
    '  Purchase top-up credits in your browser',
    '  Switch model',
    '  Continue with another available model (/model)',
    '  Not now',
    '',
    'Keyboard: ↑/↓ Navigate  enter Select  esc Close',
    '',
    '? for shortcuts   auto · Gemini Carbon · high',
  ]
  const parsed0 = readAgyQuotaLimitDialog(ultraOpt0)
  assert.deepEqual(parsed0, {
    title: 'Quota limit reached (Google AI Ultra)',
    subtitle: 'You are subscribed to the best Google AI plan.',
    selectedIdx: 0,
    options: [
      { label: 'Add AI credits', description: 'Purchase top-up credits in your browser', selected: true },
      { label: 'Switch model', description: 'Continue with another available model (/model)', selected: false },
      { label: 'Not now', selected: false },
    ],
  })

  // 1b. Cursor on option 2 (Switch model)
  const ultraOpt1 = [
    'Antigravity CLI  quota limit reached',
    'Quota limit reached  (Google AI Ultra)',
    'You are subscribed to the best Google AI plan.',
    '',
    '  Add AI credits',
    '  Purchase top-up credits in your browser',
    '> Switch model',
    '  Continue with another available model (/model)',
    '  Not now',
    '',
    'Keyboard: ↑/↓ Navigate  enter Select  esc Close',
  ]
  const parsed1 = readAgyQuotaLimitDialog(ultraOpt1)
  assert.equal(parsed1?.selectedIdx, 1)
  assert.deepEqual(
    parsed1?.options.map((o) => [o.label, o.selected]),
    [
      ['Add AI credits', false],
      ['Switch model', true],
      ['Not now', false],
    ],
  )

  // 1c. Cursor on option 3 (Not now) with Unicode cursor ❯ and box borders
  const ultraOpt2 = [
    '╭──────────────────────────────────────────────────────╮',
    '│ Quota limit reached  (Google AI Pro)                 │',
    '│ You reached your current plan quota.                 │',
    '│                                                      │',
    '│   Add AI credits                                     │',
    '│   Purchase top-up credits in your browser            │',
    '│   Switch model                                       │',
    '│   Continue with another available model (/model)     │',
    '│ ❯ Not now                                            │',
    '│                                                      │',
    '│ Keyboard: ↑/↓ Navigate  enter Select  esc Close      │',
    '╰──────────────────────────────────────────────────────╯',
  ]
  const parsed2 = readAgyQuotaLimitDialog(ultraOpt2)
  assert.equal(parsed2?.title, 'Quota limit reached (Google AI Pro)')
  assert.equal(parsed2?.selectedIdx, 2)
  assert.equal(parsed2?.options.length, 3)
  assert.equal(parsed2?.options[2].label, 'Not now')
  assert.equal(parsed2?.options[2].selected, true)

  // 1d. Out of AI credits with wrapped descriptions and 4 options
  const outOfCredits = [
    'Antigravity CLI  out of AI credits',
    'Out of AI credits  (Google AI Pro)',
    'You have used all of your available AI credits.',
    '',
    '> Add AI credits',
    '  Purchase top-up credits in',
    '  your browser',
    '  Upgrade plan',
    '  Upgrade to Google AI Ultra for',
    '  higher limits',
    '  Switch model',
    '  Continue with another',
    '  available model (/model)',
    '  Not now',
    '',
    'Keyboard: ↑/↓ Navigate  enter Select  esc Close',
  ]
  const parsedCredits = readAgyQuotaLimitDialog(outOfCredits)
  assert.equal(parsedCredits?.title, 'Out of AI credits (Google AI Pro)')
  assert.equal(parsedCredits?.subtitle, 'You have used all of your available AI credits.')
  assert.equal(parsedCredits?.options.length, 4)
  assert.equal(parsedCredits?.options[0].description, 'Purchase top-up credits in your browser')
  assert.equal(parsedCredits?.options[1].label, 'Upgrade plan')
  assert.equal(parsedCredits?.options[1].description, 'Upgrade to Google AI Ultra for higher limits')
  assert.equal(parsedCredits?.options[2].label, 'Switch model')
  assert.equal(parsedCredits?.options[2].description, 'Continue with another available model (/model)')
  assert.equal(parsedCredits?.options[3].label, 'Not now')

  // 1e. Upgrade to keep going variant
  const upgrade = [
    'Upgrade to keep going  (Google AI Pro)',
    '',
    '› Upgrade plan',
    '  Switch model',
    '  Not now',
    '',
    'Keyboard: ↑/↓ Navigate  enter Select  esc Close',
  ]
  const parsedUpgrade = readAgyQuotaLimitDialog(upgrade)
  assert.equal(parsedUpgrade?.title, 'Upgrade to keep going (Google AI Pro)')
  assert.equal(parsedUpgrade?.options.length, 3)
  assert.equal(parsedUpgrade?.selectedIdx, 0)

  // 1f. Negative cases — MUST return null!
  // Claude notice (no quota header, no cursor)
  assert.equal(
    readAgyQuotaLimitDialog([
      '────────────────────────────────────────────────────',
      "We're changing auto mode to no longer charge for classifier requests in Claude Code.",
      '',
      'Enter to continue · Esc to cancel',
    ]),
    null,
    'Claude notice must not match agy quota dialog',
  )
  // /model picker (no quota header)
  assert.equal(
    readAgyQuotaLimitDialog([
      'Select model',
      'Choose a model for this session',
      '',
      '> Gemini Carbon',
      '  Gemini Neon',
      '  Gemini Helium',
      '',
      'Keyboard: ↑/↓ Navigate  enter Select  esc Close',
    ]),
    null,
    '/model picker must not match agy quota dialog',
  )
  // Tool permission prompt (numbered options, no quota header)
  assert.equal(
    readAgyQuotaLimitDialog([
      'Allow running this command?',
      '$ rm -rf /tmp/foo',
      '❯ 1. Yes',
      '  2. No',
      'Enter to confirm · Esc to cancel',
    ]),
    null,
    'permission prompt must not match agy quota dialog',
  )
  // Plain chat text mentioning quota limit without a menu
  assert.equal(
    readAgyQuotaLimitDialog([
      'Assistant: You hit a quota limit reached error earlier.',
      'Please try again later.',
      '> ',
    ]),
    null,
    'plain chat text must not match agy quota dialog',
  )

  // 1g. P1-2: Active PromptModel input boxes containing pasted quota-like drafts MUST return null
  assert.equal(
    readAgyQuotaLimitDialog([
      '────────────────────────────────────────',
      '> Quota limit reached',
      '  > Not now',
      '    Switch model',
      '────────────────────────────────────────',
      '? for shortcuts   auto · Gemini',
    ]),
    null,
    'PromptModel composer draft with pasted quota text must return null',
  )
  assert.equal(
    readAgyQuotaLimitDialog([
      '────────────────────────────────────────',
      '> ',
      '  Quota limit reached (Google AI Ultra)',
      '  > 1. Add AI credits',
      '    2. Switch model',
      '    3. Not now',
      '────────────────────────────────────────',
      '? for shortcuts',
    ]),
    null,
    'multi-line PromptModel composer draft must return null',
  )
  assert.equal(
    readAgyQuotaLimitDialog([
      '────────────────────────────────────────',
      '> ',
      '  Quota limit reached (Google AI Ultra)',
      '  > Add AI credits',
      '    Switch model',
      '    Not now',
      '────────────────────────────────────────',
      '? for shortcuts   auto · Gemini Carbon · high',
    ]),
    null,
    'multi-line PromptModel composer draft with unnumbered quota text must return null',
  )
  // Folded PromptModel draft with auxiliary lines above `>`, matching-width context divider, ActiveItems & wrapped status footer
  assert.equal(
    readAgyQuotaLimitDialog([
      '────── ctx 42% ─────────',
      '  ↑ 5 more lines',
      '  📎 1 image',
      '> Quota limit reached',
      '  > Not now',
      '    Switch model',
      '────────────────────────',
      '  ● [20:38:04] 4m timer running',
      '? for shortcuts   auto · Gemini Carbon',
      '  · high',
    ]),
    null,
    'folded PromptModel draft with auxiliary lines, context divider, and ActiveItems footer must return null',
  )
  assert.equal(
    readAgyQuotaLimitDialog([
      '──── ctx 42% · 84k/200k ────',
      '  ⎿ Interrupted',
      '> Quota limit reached (Google AI Ultra)',
      '  > Add AI credits',
      '    Switch model',
      '    Not now',
      '  Keyboard: ↑/↓ Navigate  enter Select  esc Close',
      '────────────────────────────',
      '  ● Agent(explore) running',
      '  ↑ 2 more',
      '────────────────────────────',
      '? for shortcuts   auto · Gemini Carbon · high',
    ]),
    null,
    'PromptModel with interrupt chrome, pasted Keyboard footer, and ActiveItems divider box must return null',
  )
  // Round 2 counterexample A: indented 20-char rule pasted inside a 60-col PromptModel composer box
  assert.equal(
    readAgyQuotaLimitDialog([
      '─'.repeat(60),
      '> Explain this',
      '  ' + '─'.repeat(20),
      '  Quota limit reached',
      '  > Not now',
      '    Switch model',
      '─'.repeat(60),
      '? for shortcuts   auto · Gemini',
    ]),
    null,
    'indented 20-char rule pasted inside 60-col PromptModel box must return null',
  )
  // Round 2 counterexample B: full-width 60-char rule pasted inside a 60-col PromptModel box below `> Explain this`
  assert.equal(
    readAgyQuotaLimitDialog([
      '─'.repeat(60),
      '> Explain this',
      '─'.repeat(60),
      '  Quota limit reached',
      '  > Not now',
      '    Switch model',
      '─'.repeat(60),
      '? for shortcuts   auto · Gemini',
    ]),
    null,
    'full-width 60-char rule pasted inside 60-col PromptModel box must return null',
  )
  // Genuine LimitOptionsModel surrounded by top/bottom decorative rules still parses cleanly
  const fencedGenuine = readAgyQuotaLimitDialog([
    '────────────────────────────────────────',
    'Antigravity CLI  quota limit reached',
    'Quota limit reached  (Google AI Ultra)',
    'You are subscribed to the best Google AI plan.',
    '',
    '> Add AI credits',
    '  Purchase top-up credits in your browser',
    '  Switch model',
    '  Continue with another available model (/model)',
    '  Not now',
    '',
    'Keyboard: ↑/↓ Navigate  enter Select  esc Close',
    '────────────────────────────────────────',
    '? for shortcuts   auto · Gemini Carbon · high',
  ])
  assert.equal(fencedGenuine?.title, 'Quota limit reached (Google AI Ultra)')
  assert.equal(fencedGenuine?.options.length, 3)
  assert.equal(fencedGenuine?.selectedIdx, 0)
}

// ============================================================================
// 2. describeConversationRefusal — picker (!forModel vs forModel) & model_elsewhere
// ============================================================================
{
  const pickerErr = new ApiError('picker')
  const sendMsg = describeConversationRefusal(pickerErr, { agent: 'agy', forModel: false })
  assert.equal(sendMsg, tEn('convo.err.pickerOpenSend'))
  assert.doesNotMatch(sendMsg, /Claude Code|it was left/i)

  const agyModelMsg = describeConversationRefusal(pickerErr, { agent: 'agy', forModel: true })
  assert.equal(agyModelMsg, tEn('convo.err.agyPicker'))
  assert.match(agyModelMsg, /Antigravity/)
  assert.doesNotMatch(agyModelMsg, /it was left/i)

  for (const [agent, expectedKey] of [
    ['claude', 'convo.err.picker'],
    ['codex', 'convo.err.codexPicker'],
    ['opencode', 'convo.err.opencodePicker'],
    ['devin', 'convo.err.devinPicker'],
  ]) {
    const msg = describeConversationRefusal(pickerErr, { agent, forModel: true })
    assert.equal(msg, tEn(expectedKey), `picker message for ${agent}`)
    assert.doesNotMatch(msg, /it was left/i, `${agent} picker message must not end with awkward "it was left"`)
  }

  const elsewhereErr = new ApiError('model_elsewhere')
  assert.equal(describeConversationRefusal(elsewhereErr, { agent: 'claude', forModel: true }), tEn('convo.err.modelElsewhere'))
  const agyElsewhere = describeConversationRefusal(elsewhereErr, { agent: 'agy', forModel: true })
  assert.match(agyElsewhere, /^Antigravity switched to a different model/)
  const codexElsewhere = describeConversationRefusal(elsewhereErr, { agent: 'codex', forModel: true })
  assert.match(codexElsewhere, /^Codex switched to a different model/)

  // Ensure both zh and en entries exist for all new i18n keys
  for (const key of [
    'agyQuota.tag',
    'agyQuota.closeEsc',
    'agyQuota.opt.addCredits',
    'agyQuota.opt.switchModel',
    'agyQuota.opt.notNow',
    'agyQuota.opt.upgrade',
    'agyQuota.desc.addCredits',
    'agyQuota.desc.switchModel',
    'convo.err.pickerOpenSend',
    'convo.err.agyPicker',
    'convo.err.modelElsewhereAgent',
    'convo.taskPausedAt',
    'convo.taskPaused',
  ]) {
    assert.ok(zh.has(key), `missing zh key ${key}`)
    assert.ok(en.has(key), `missing en key ${key}`)
  }
}

// ============================================================================
// 3. formatTasksSummary — activeWorking = true vs false
// ============================================================================
{
  const tasks = [
    { subject: 'Step 1', status: 'completed' },
    { subject: 'Step 2', status: 'completed' },
    { subject: 'Step 3', status: 'completed' },
    { subject: 'Step 4', status: 'completed' },
    { subject: 'Run integration suite', status: 'in_progress' },
    { subject: 'Summarize', status: 'pending' },
  ]
  const activeEn = formatTasksSummary(tasks, false, tEn, true)
  assert.equal(activeEn.head, 'Tasks: 4/6 done')
  assert.equal(activeEn.detail, 'Working on #5: Run integration suite')

  const pausedEn = formatTasksSummary(tasks, false, tEn, false)
  assert.equal(pausedEn.head, 'Tasks: 4/6 done')
  assert.equal(pausedEn.detail, 'Paused at #5: Run integration suite')

  const activeZh = formatTasksSummary(tasks, false, tZh, true)
  assert.equal(activeZh.detail, '正在做第 5 项：Run integration suite')

  const pausedZh = formatTasksSummary(tasks, false, tZh, false)
  assert.equal(pausedZh.detail, '停在第 5 项：Run integration suite')
}

// ============================================================================
// 4. shouldClearModelSwitchError & shouldClearSendError — blocker clear & turn advance
// ============================================================================
{
  const modelErr = {
    bind: 'b1',
    model: 'Gemini Carbon',
    effort: 'high',
    endSeq: 10,
    entryCount: 10,
    blockerBacked: true,
  }
  assert.equal(
    shouldClearModelSwitchError(modelErr, {
      bindKey: 'b1',
      model: 'Gemini Carbon',
      effort: 'high',
      endSeq: 10,
      entryCount: 10,
      hasActiveBlocker: true,
      sawBlockerClear: false,
    }),
    false,
  )
  assert.equal(
    shouldClearModelSwitchError(modelErr, {
      bindKey: 'b1',
      model: 'Gemini Carbon',
      effort: 'high',
      endSeq: 10,
      entryCount: 10,
      hasActiveBlocker: false,
      sawBlockerClear: true,
    }),
    true,
    'blocker-backed modelSwitchErr must clear when blocker clears',
  )
  assert.equal(
    shouldClearModelSwitchError(modelErr, {
      bindKey: 'b1',
      model: 'Gemini Carbon',
      effort: 'high',
      endSeq: 11,
      entryCount: 10,
    }),
    true,
    'modelSwitchErr must clear when endSeq advances',
  )
  assert.equal(
    shouldClearModelSwitchError(modelErr, {
      bindKey: 'b1',
      model: 'Gemini Carbon',
      effort: 'high',
      endSeq: 10,
      entryCount: 11,
    }),
    true,
    'modelSwitchErr must clear when entryCount increases',
  )

  const sendErr = { bind: 'b1', endSeq: 10, entryCount: 10, blockerBacked: true }
  assert.equal(
    shouldClearSendError(sendErr, {
      bindKey: 'b1',
      endSeq: 10,
      entryCount: 10,
      hasActiveBlocker: false,
      sawBlockerClear: true,
    }),
    true,
    'blocker-backed sendErr must clear when blocker clears',
  )
  assert.equal(
    shouldClearSendError(
      { bind: 'b1', endSeq: 10, entryCount: 10, blockerBacked: false },
      { bindKey: 'b1', endSeq: 10, entryCount: 10, hasActiveBlocker: false, sawBlockerClear: true },
    ),
    false,
    'non-blocker sendErr must not clear solely on sawBlockerClear',
  )

  // 4b. Pre-submit typed send error deduplication against inline SentNote recovery card
  assert.equal(isPreSubmitTypedSendError('typed_check_failed', 'after_type'), true)
  assert.equal(isPreSubmitTypedSendError('typed_check_failed', undefined), true)
  assert.equal(isPreSubmitTypedSendError('typed_check_failed', 'after_enter'), false)
  assert.equal(isPreSubmitTypedSendError('typed_not_sent'), true)
  assert.equal(isPreSubmitTypedSendError('enter_not_taken'), true)
  assert.equal(isPreSubmitTypedSendError('typed_other_view'), false)

  assert.equal(hasActiveInlineRecoveryCard([]), false)
  assert.equal(hasActiveInlineRecoveryCard([{ state: 'waiting' }]), false)
  assert.equal(hasActiveInlineRecoveryCard([{ state: 'waiting', look: 'looking' }]), false)
  assert.equal(hasActiveInlineRecoveryCard([{ state: 'waiting', look: { went: false, inInput: false } }]), false)
  assert.equal(hasActiveInlineRecoveryCard([{ state: 'stuck', unknownResult: true }]), false)
  assert.equal(hasActiveInlineRecoveryCard([{ state: 'stuck', look: { went: { agent: 'sub' } } }]), false)
  assert.equal(hasActiveInlineRecoveryCard([{ state: 'stuck' }]), true)
  assert.equal(hasActiveInlineRecoveryCard([{ state: 'waiting', look: { went: false, inInput: true } }]), true)

  const preSubmitErr = { bind: 'b1', endSeq: 10, entryCount: 10, code: 'typed_check_failed', stage: 'after_type' }
  assert.equal(
    shouldClearSendError(preSubmitErr, {
      bindKey: 'b1',
      endSeq: 10,
      entryCount: 10,
      hasInlineRecoveryCard: hasActiveInlineRecoveryCard([{ state: 'waiting', look: 'looking' }]),
    }),
    false,
    'typed_check_failed (after_type) must stay visible while sent-missing look is still unconfirmed',
  )
  assert.equal(
    shouldClearSendError(preSubmitErr, {
      bindKey: 'b1',
      endSeq: 10,
      entryCount: 10,
      hasInlineRecoveryCard: hasActiveInlineRecoveryCard([{ state: 'stuck' }]),
    }),
    true,
    'typed_check_failed (after_type) must auto-clear once inline recovery card (state=stuck) is active',
  )
  assert.equal(
    shouldClearSendError(preSubmitErr, {
      bindKey: 'b1',
      endSeq: 10,
      entryCount: 10,
      hasInlineRecoveryCard: hasActiveInlineRecoveryCard([{ state: 'waiting', look: { went: false, inInput: true } }]),
    }),
    true,
    'typed_check_failed (after_type) must auto-clear when look.inInput is confirmed true',
  )

  const postSubmitErr = { bind: 'b1', endSeq: 10, entryCount: 10, code: 'typed_check_failed', stage: 'after_enter' }
  assert.equal(
    shouldClearSendError(postSubmitErr, {
      bindKey: 'b1',
      endSeq: 10,
      entryCount: 10,
      hasInlineRecoveryCard: false,
    }),
    false,
    'typed_check_failed (after_enter) must stay visible when inInput is not confirmed',
  )
  assert.equal(
    shouldClearSendError(postSubmitErr, {
      bindKey: 'b1',
      endSeq: 10,
      entryCount: 10,
      hasInlineRecoveryCard: true,
    }),
    false,
    'typed_check_failed (after_enter) must NOT be suppressed as pre-submit',
  )
}

// ============================================================================
// 5. Source & CSS regression guards
// ============================================================================
{
  const treeSrc = readSrc('../src/terminal/HostProjectTree.tsx')
  assert.match(
    treeSrc,
    /const\s+bgInd\s*=\s*!node\.isHardAsk\s*&&\s*!node\.isRunning\s*&&\s*!node\.isOutcome\s*&&\s*node\.bgIndicator\?\.kind\s*===\s*'running'\s*\?\s*node\.bgIndicator\s*:\s*null/,
    'HostProjectTree.tsx must restrict bgInd to kind === running',
  )

  const termCss = readSrc('../src/styles/terminal.css')
  assert.match(
    termCss,
    /\.convo-col\s*\{\s*width:\s*100%;\s*max-width:\s*800px;\s*box-sizing:\s*border-box;/,
    '.convo-col must align with .convo-dock max-width: 800px',
  )
  assert.match(
    termCss,
    /\.convo-work-body:not\(\.is-solo\)\s*>\s*\.convo-trouble\s*\{\s*margin-left:\s*-24px;\s*\}/,
    'unfolded turn trouble card must cancel 24px work-body indent on desktop',
  )

  const agentsChatSrc = readSrc('../src/pages/AgentsChat.tsx')
  assert.match(
    agentsChatSrc,
    /key=\{'live ' \+ bindKey\}[\s\S]*?canNotice:\s*true/,
    'inline live PanelWindow must enable canNotice for native cards',
  )
  assert.match(
    agentsChatSrc,
    /\{blocked && !askHides && !\(showInlineLive && showBlockerTerminal\) && \(/,
    'composer-blocked-bar must hide while inline blocker PanelWindow is already visible above composer',
  )
  assert.match(
    agentsChatSrc,
    /const hasInlineRecoveryCard = hasActiveInlineRecoveryCard\(shownSent\)/,
    'AgentsChat must compute hasInlineRecoveryCard from shownSent',
  )
  assert.match(
    agentsChatSrc,
    /reportSendError\(sentBind, msg, liveHint, \{ code: e\.code, stage \}\)/,
    'AgentsChat must forward code & stage metadata on typed_* send errors',
  )
  assert.match(
    agentsChatSrc,
    /enterRef\.current = async[\s\S]*?sendErrMetaRef\.current = null\s*\n\s*setSendErr\(\(cur\) => \(cur && ofThis\(cur\.bind\) \? null : cur\)\)/,
    'Submit now (sent-enter) success must clear sendErr',
  )
  assert.match(
    agentsChatSrc,
    /withdrawDraftRef\.current = async[\s\S]*?sendErrMetaRef\.current = null\s*\n\s*setSendErr\(\(cur\) => \(cur && ofThis\(cur\.bind\) \? null : cur\)\)/,
    'Withdraw to input box success must clear sendErr',
  )

  const panelWinSrc = readSrc('../src/terminal/PanelWindow.tsx')
  assert.match(panelWinSrc, /readAgyQuotaLimitDialog\(plainLines\)/)
  assert.match(panelWinSrc, /const selectAgyQuotaOption = useCallback/)
  assert.match(panelWinSrc, /verifiedOpt\.label !== targetLabel/)
  assert.match(panelWinSrc, /quotaActing:\s*false/)
  assert.match(panelWinSrc, /if \(a\.quotaActing\) return/)
  assert.match(panelWinSrc, /a\.quotaActing = false[\s\S]*?if \(a\.queue\.length > 0\) a\.queue\.length = 0/)
  assert.match(
    panelWinSrc,
    /disabled=\{pumping\} onClick=\{\(\) => setRawView\(true\)\}/,
    'AgyQuotaLimitCard Terminal toggle must disable while selectAgyQuotaOption is in flight',
  )

  // P1-5: NewAgentDialog preserves initialDraft.defaultDir across draft tab remounts
  const newAgentSrc = readSrc('../src/terminal/newAgent.tsx')
  assert.match(
    newAgentSrc,
    /const \[defaultDir, setDefaultDir\] = useState\(\s*\(\) =>\s*initialDraft\?\.defaultDir !== undefined\s*\?\s*initialDraft\.defaultDir\.trim\(\)\s*:/,
    'NewAgentDialog must initialize defaultDir from initialDraft.defaultDir (never user-edited initialDraft.dir)',
  )
  const draftPolicySrc = readSrc('../src/terminal/draftTabPolicy.ts')
  const { hasUnsavedDraftContent } = await loadTS('../src/terminal/draftTabPolicy.ts', (s) =>
    s
      .replace(/^import type .*\n/gm, '')
      .replace(/import .* from '\.\/agentWindow'\n/g, ''),
  )
  // Simulate draft tab opened with defaultDir="~/", user edits dir="~/work", switches tab (unmount), switches back (remount)
  const savedBeforeUnmount = { dir: '~/work', defaultDir: '~/' }
  const remountDefaultDir =
    savedBeforeUnmount.defaultDir !== undefined ? savedBeforeUnmount.defaultDir.trim() : '/fallback'
  const remountDir = savedBeforeUnmount.dir || remountDefaultDir
  const snapAfterRemount = { dir: remountDir, defaultDir: remountDefaultDir }
  assert.equal(snapAfterRemount.defaultDir, '~/', 'defaultDir must remain original baseline after remount')
  assert.equal(snapAfterRemount.dir, '~/work', 'edited dir must remain preserved after remount')
  assert.equal(
    hasUnsavedDraftContent(snapAfterRemount),
    true,
    'draft tab with only dir edited must stay dirty after remount so Close Others never silently closes it',
  )

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(convoSrc, /<Tasks[\s\S]*?activeWorking=\{working \|\| convo\.agentStatus === 'busy'\}/)
  assert.match(convoSrc, /t\(activeWorking \? 'convo\.taskDoing' : 'convo\.taskPaused'\)/)
}

console.log('agy quota and dock polish tests: all passed')
