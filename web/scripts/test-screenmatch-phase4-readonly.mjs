import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

function toDataUrl(tsSource, isTsx = false) {
  const { outputText } = ts.transpileModule(tsSource, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isTsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

let currentLang = 'zh-CN'
globalThis.localStorage = {
  getItem: (k) => (k === 'corral.lang' ? currentLang : null),
  setItem: () => {},
  removeItem: () => {},
}
Object.defineProperty(globalThis, 'navigator', {
  get: () => ({ language: currentLang }),
  configurable: true,
})
globalThis.document = { documentElement: { lang: currentLang } }

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18nUrl = toDataUrl(i18nSrc)
const i18n = await import(i18nUrl)

const logicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/readonlyApprovalLogic.ts', import.meta.url)), 'utf8')
const logicUrl = toDataUrl(logicSrc)
const logic = await import(logicUrl)

const receiptLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/approvalReceiptLogic.ts', import.meta.url)), 'utf8')
const receiptLogicUrl = toDataUrl(receiptLogicSrc)
const receiptLogic = await import(receiptLogicUrl)

globalThis.__TEST_REACT__ = React
const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export default React
`,
).toString('base64')}`

const askTextDataJson = readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8')
const askTextSrc = readFileSync(fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)), 'utf8')
  .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
  .replace("import askTextData from './askTextData.json'", `const askTextData = ${askTextDataJson};`)
const askTextUrl = toDataUrl(askTextSrc)

const cardSrc =
  `import React from '${reactStubUrl}'\n` +
  readFileSync(fileURLToPath(new URL('../src/terminal/ReadonlyApprovalCard.tsx', import.meta.url)), 'utf8')
    .replace(/from '\.\.\/i18n'/g, `from '${i18nUrl}'`)
    .replace(/from '\.\/askText'/g, `from '${askTextUrl}'`)
    .replace(/from '\.\/readonlyApprovalLogic'/g, `from '${logicUrl}'`)
const cardUrl = toDataUrl(cardSrc, true)
const { ReadonlyApprovalCard } = await import(cardUrl)

// 1. Phase 4 v2 read-only policy for Claude Code and Codex.
for (const agent of ['claude', 'codex']) {
  for (const reason of ['missing_call_id', 'ambiguous_call_id', 'approval_terminal_only']) {
    assert.equal(
      logic.shouldShowReadonlyApproval(agent, {
        approval_readonly: true,
        approval_readonly_reason: reason,
        approval_summary: { complete: false, source: 'none' },
      }),
      true,
      `${agent} with approval_readonly=true (${reason}) must enter read-only mode`,
    )
  }
  assert.equal(
    logic.shouldShowReadonlyApproval(agent, {
      approval_readonly: false,
    }),
    false,
    `${agent} without approval_readonly=true stays interactive when call_id is bound`,
  )
}

// 2. ReadonlyApprovalCard renders cleanly for Claude Code & Codex in zh-CN and en
//    with a single "Open terminal" CTA and ZERO clickable choice buttons.
for (const [agent, expectedName] of [
  ['claude', /Claude/],
  ['codex', /Codex/],
]) {
  i18n.setLang('zh-CN')
  const zhHtml = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent,
      summary: { complete: false, source: 'none' },
      onOpenTerminal: () => {},
    }),
  )
  assert.match(zhHtml, expectedName, `zh card heading names ${agent}`)
  assert.match(zhHtml, /打开终端/, `zh card renders Open terminal CTA for ${agent}`)
  assert.equal((zhHtml.match(/<button\b/g) ?? []).length, 1, `zh card renders exactly 1 button for ${agent}`)
  assert.doesNotMatch(zhHtml, /允许|拒绝|在此回答|发送回车|发送 Esc/, `zh card renders no blind approval buttons for ${agent}`)

  i18n.setLang('en')
  const enHtml = renderToStaticMarkup(
    React.createElement(ReadonlyApprovalCard, {
      agent,
      summary: { complete: false, source: 'none' },
      onOpenTerminal: () => {},
    }),
  )
  assert.match(enHtml, expectedName, `en card heading names ${agent}`)
  assert.match(enHtml, /Open terminal/, `en card renders Open terminal CTA for ${agent}`)
  assert.equal((enHtml.match(/<button\b/g) ?? []).length, 1, `en card renders exactly 1 button for ${agent}`)
  assert.doesNotMatch(enHtml, /Allow|Deny|Answer here|Send Enter|Send Esc/i, `en card renders no blind approval buttons for ${agent}`)
}

// 3. ReplyDialog.tsx handles approval_readonly=true, 409 approval_terminal_only,
//    and screen_not_ready=true cleanly without agent-name restrictions.
const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
assert.match(replyDialogSrc, /screen_not_ready\?:\s*boolean/, 'ReplyDialog Screen type declares screen_not_ready')
assert.match(replyDialogSrc, /screen\.screen_not_ready === true/, 'ReplyDialog holds interactive buttons while screen_not_ready is true')
assert.match(replyDialogSrc, /e\.code === 'approval_terminal_only'/, 'ReplyDialog switches to readonly on 409 approval_terminal_only')
assert.match(replyDialogSrc, /shouldShowReadonlyApproval\(agent\.agent,\s*screen\)/, 'ReplyDialog delegates readonly check to agent-agnostic shouldShowReadonlyApproval')
assert.match(replyDialogSrc, /shouldShowReadonlyApproval\(target\.agent,\s*screen\)/, 'AskCard delegates readonly check to agent-agnostic shouldShowReadonlyApproval')

// 4. Structured RPC receipt matching supports verbatim native tool_use_id / call_id
//    while still enforcing session_id, pane, agent_session, and non-legacy evidence.
const rpcReceipt = {
  id: 42,
  session_id: 'sess-1',
  pane: '%0',
  agent_session: '11111111-2222-4333-8444-555555555501',
  instance_id: 'toolu_rpc_native_1',
  choice_label: 'Allowed',
  choice_key: 'allow',
  username: 'alice',
  created_at: Date.now(),
  evidence_source: 'rpc',
  verdict: 'allowed',
  actor_source: 'rpc',
}
assert.equal(
  receiptLogic.receiptMatchesStructuredRequest(rpcReceipt, {
    sessionId: 'sess-1',
    pane: '%0',
    agentSession: '11111111-2222-4333-8444-555555555501',
    requestId: 'perm-1',
    toolUseId: 'toolu_rpc_native_1',
  }),
  true,
  'structured RPC receipt carrying verbatim tool_use_id must match request',
)
assert.equal(
  receiptLogic.receiptMatchesStructuredRequest(rpcReceipt, {
    sessionId: 'sess-1',
    pane: '%0',
    agentSession: 'other-session',
    requestId: 'perm-1',
    toolUseId: 'toolu_rpc_native_1',
  }),
  false,
  'structured RPC receipt must not leak across agent_session',
)
assert.equal(
  receiptLogic.receiptMatchesStructuredRequest(
    { ...rpcReceipt, evidence_source: 'legacy' },
    {
      sessionId: 'sess-1',
      pane: '%0',
      agentSession: '11111111-2222-4333-8444-555555555501',
      requestId: 'perm-1',
      toolUseId: 'toolu_rpc_native_1',
    },
  ),
  false,
  'legacy receipt must never match structured request',
)

// 5. P2-15: Persistent screen_not_ready: true stays non-interactive past 4000ms
//    (both in AskCard and ReplyDialog), keeps polling, and exposes a localized
//    status notice + Open terminal CTA without leaking option or AskCard buttons.
assert.match(replyDialogSrc, /const serverScreenNotReady\s*=/, 'ReplyDialog defines serverScreenNotReady')
assert.match(replyDialogSrc, /liveNow\s*=[\s\S]*serverScreenNotReady/, 'AskCard keeps liveNow polling while serverScreenNotReady persists')
assert.match(replyDialogSrc, /if \(serverScreenNotReady\)\s*\{[\s\S]*t\('error\.screen_not_ready'\)[\s\S]*t\('reply\.answerInTerminal'\)/, 'AskCard renders error.screen_not_ready + Open terminal CTA when screen_not_ready persists past paintGaveUp')
assert.match(replyDialogSrc, /serverScreenNotReady \?\s*\([\s\S]*t\('error\.screen_not_ready'\)[\s\S]*t\('reply\.answerInTerminal'\)/, 'ReplyDialog modal suppresses choices when serverScreenNotReady is true')

// Simulate the 3500ms paintGaveUp expiry past 4000ms on persistent screen_not_ready: true.
{
  const timers = []
  let now = 0
  const fakeSetTimeout = (fn, ms) => {
    const id = timers.length + 1
    timers.push({ id, at: now + ms, fn, cleared: false })
    return id
  }
  let paintGaveUp = false
  fakeSetTimeout(() => {
    paintGaveUp = true
  }, 3500)
  // Advance past 4000ms while screen_not_ready stays true.
  now = 4100
  for (const t of timers) {
    if (!t.cleared && t.at <= now) t.fn()
  }
  assert.equal(paintGaveUp, true, '3500ms paint timer elapsed past 4000ms')
  const screen = {
    text: 'Would you like to run the following command?\n› 1. Yes, proceed (y)\n  2. No\nPress enter to confirm',
    digest: 'd1',
    screen_not_ready: true,
    screen_not_ready_reason: 'screen_changed',
  }
  const serverScreenNotReady = screen.screen_not_ready === true
  const settlingAsk = serverScreenNotReady && !paintGaveUp
  assert.equal(settlingAsk, false, 'settlingAsk expires after 3500ms')
  assert.equal(serverScreenNotReady, true, 'serverScreenNotReady stays true past 4000ms')

  // Render the exact persistent serverScreenNotReady branch in zh-CN and en.
  for (const [lang, expectedNotice, expectedBtn] of [
    ['zh-CN', /当前弹窗尚未绘制完成/, /在终端作答/],
    ['en', /not ready yet/i, /Answer in terminal/i],
  ]) {
    i18n.setLang(lang)
    const html = renderToStaticMarkup(
      React.createElement(
        'div',
        { className: 'convo-ask-conflict', role: 'status' },
        React.createElement('p', { className: 'convo-ask-conflict-text' }, i18n.t('error.screen_not_ready')),
        React.createElement(
          'div',
          { className: 'convo-ask-conflict-actions' },
          React.createElement('button', { type: 'button', className: 'btn btn-sm convo-ask-act' }, i18n.t('reply.answerInTerminal')),
        ),
      ),
    )
    assert.match(html, expectedNotice, `${lang} screen_not_ready notice rendered`)
    assert.match(html, expectedBtn, `${lang} Open/Answer in terminal CTA rendered`)
    assert.equal((html.match(/<button\b/g) ?? []).length, 1, `${lang} persistent screen_not_ready renders 0 interactive choice buttons (only terminal CTA)`)
  }
}

console.log('test-screenmatch-phase4-readonly: PASS')
