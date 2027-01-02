import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import React from '../node_modules/react/index.js'
import { renderToStaticMarkup } from '../node_modules/react-dom/server.node.js'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')

// Stub browser globals before importing i18n/components.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const cache = new Map()
function transpileFile(absPath, replacements = {}) {
  const key = absPath + JSON.stringify(replacements)
  if (cache.has(key)) return cache.get(key)
  let src = readFileSync(absPath, 'utf8')
  for (const [from, to] of Object.entries(replacements)) {
    src = src.replaceAll(from, to)
  }
  const isTsx = absPath.endsWith('.tsx')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(isTsx ? { jsx: ts.JsxEmit.ReactJSX } : {}),
    },
  })
  const reactUrl = new URL('../node_modules/react/index.js', import.meta.url).href
  const jsxUrl = new URL('../node_modules/react/jsx-runtime.js', import.meta.url).href
  const rewritten = outputText
    .replaceAll(`'react'`, `'${reactUrl}'`)
    .replaceAll(`"react"`, `"${reactUrl}"`)
    .replaceAll(`'react/jsx-runtime'`, `'${jsxUrl}'`)
    .replaceAll(`"react/jsx-runtime"`, `"${jsxUrl}"`)
  const url = `data:text/javascript;base64,${Buffer.from(rewritten).toString('base64')}`
  cache.set(key, url)
  return url
}

function makeStubUrl(code) {
  return `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`
}

const i18nUrl = transpileFile(join(srcDir, 'i18n.ts'))
const sendTextUrl = transpileFile(join(srcDir, 'terminal', 'sendText.ts'))
const askTextUrl = makeStubUrl(`export function choiceText(s) { return { text: s } }`)
const apiStubUrl = makeStubUrl(`
export class ApiError extends Error { constructor(c, m, e) { super(m); this.code = c; this.extra = e } }
export function errorText(e) { return String(e) }
export async function api() { throw new Error('unexpected api call in SSR test') }
`)
const showTermUrl = makeStubUrl(`import React from '${new URL('../node_modules/react/index.js', import.meta.url).href}'; export const ShowTerminal = React.createContext(null)`)
const ownBoxUrl = makeStubUrl(`export function OwnBox() { return null }`)
const pushEventsLogicUrl = transpileFile(join(srcDir, 'terminal', 'pushEventsLogic.ts'))
const approvalReceiptLogicUrl = transpileFile(join(srcDir, 'terminal', 'approvalReceiptLogic.ts'), {
  "'../i18n'": `'${i18nUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
})
const structuredPermLogicUrl = transpileFile(join(srcDir, 'terminal', 'structuredPermLogic.ts'), {
  "'./sendText'": `'${sendTextUrl}'`,
})
const structuredPlanLogicUrl = transpileFile(join(srcDir, 'terminal', 'structuredPlanLogic.ts'))
const structuredPlanCardUrl = makeStubUrl(`export function StructuredPlanCard() { return null }`)
const codexPermLogicUrl = transpileFile(join(srcDir, 'terminal', 'codexPermLogic.ts'), {
  "'./sendText'": `'${sendTextUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const opencodePermLogicUrl = transpileFile(join(srcDir, 'terminal', 'opencodePermLogic.ts'), {
  "'./sendText'": `'${sendTextUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const codexPermCardUrl = transpileFile(join(srcDir, 'terminal', 'codexPermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./askCard'": `'${ownBoxUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./showTerminal'": `'${showTermUrl}'`,
  "'./codexPermLogic'": `'${codexPermLogicUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const opencodePermCardUrl = transpileFile(join(srcDir, 'terminal', 'opencodePermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
  "'./opencodePermLogic'": `'${opencodePermLogicUrl}'`,
})
const devinPermLogicUrl = transpileFile(join(srcDir, 'terminal', 'devinPermLogic.ts'), {
  "'../i18n'": `'${i18nUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
})
const devinPermCardUrl = transpileFile(join(srcDir, 'terminal', 'devinPermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./devinPermLogic'": `'${devinPermLogicUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})
const agyAcpPermStubUrl = `data:text/javascript;base64,${Buffer.from(
  'export const AgyAcpPermissionCard = () => null;\nexport const isAgyAcpPermissionRequest = () => false;\n',
).toString('base64')}`
const structuredPermCardUrl = transpileFile(join(srcDir, 'terminal', 'structuredPermCard.tsx'), {
  "'../api'": `'${apiStubUrl}'`,
  "'../i18n'": `'${i18nUrl}'`,
  "'./agyAcpPermCard'": `'${agyAcpPermStubUrl}'`,
  "'./agyAcpPermLogic'": `'${agyAcpPermStubUrl}'`,
  "'./approvalReceiptLogic'": `'${approvalReceiptLogicUrl}'`,
  "'./askText'": `'${askTextUrl}'`,
  "'./pushEventsLogic'": `'${pushEventsLogicUrl}'`,
  "'./askCard'": `'${ownBoxUrl}'`,
  "'./codexPermCard'": `'${codexPermCardUrl}'`,
  "'./codexPermLogic'": `'${codexPermLogicUrl}'`,
  "'./devinPermCard'": `'${devinPermCardUrl}'`,
  "'./devinPermLogic'": `'${devinPermLogicUrl}'`,
  "'./opencodePermCard'": `'${opencodePermCardUrl}'`,
  "'./opencodePermLogic'": `'${opencodePermLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
  "'./structuredPlanCard'": `'${structuredPlanCardUrl}'`,
  "'./structuredPlanLogic'": `'${structuredPlanLogicUrl}'`,
  "'./structuredPermLogic'": `'${structuredPermLogicUrl}'`,
})

const receiptLogic = await import(approvalReceiptLogicUrl)
const { StructuredPermissionStack } = await import(structuredPermCardUrl)

const {
  applyConfirmedReceiptForLiveContext,
  receiptMatchesActivePrompt,
  receiptMatchesConversation,
  receiptMatchesStructuredRequest,
} = receiptLogic

const now = Date.now()

// ============================================================================
// Item 18: Empty pane MUST NOT act as a wildcard in receiptMatchesConversation
// ============================================================================
{
  const emptyPaneReceipt = {
    id: 10,
    session_id: 'sess-sample',
    pane: '',
    agent_session: 'sid-alpha',
    instance_id: 'req-x',
    choice_label: 'Allowed',
    verdict: 'allowed',
    evidence_source: 'rpc',
    actor_source: 'rpc',
    username: 'alice',
    created_at: now,
  }
  assert.equal(
    receiptMatchesConversation(emptyPaneReceipt, { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-alpha' }),
    false,
    'Item 18: receipt with empty pane must NOT match pane %0',
  )
  assert.equal(
    receiptMatchesConversation(emptyPaneReceipt, { sessionId: 'sess-sample', pane: '%1', agentSession: 'sid-alpha' }),
    false,
    'Item 18: receipt with empty pane must NOT match pane %1',
  )
  assert.equal(
    receiptMatchesConversation({ ...emptyPaneReceipt, pane: '%0' }, { sessionId: 'sess-sample', pane: '', agentSession: 'sid-alpha' }),
    false,
    'Item 18: query with empty pane must NOT match pane %0',
  )
}

// ============================================================================
// Item 19: Frontend matching functions MUST exclude evidence_source === 'legacy'
// ============================================================================
{
  const legacyReceipt = {
    id: 11,
    session_id: 'sess-sample',
    pane: '%0',
    agent_session: 'sid-alpha',
    instance_id: 'req-x',
    choice_label: 'Yes',
    evidence_source: 'legacy',
    username: 'alice',
    created_at: now,
  }
  assert.equal(
    receiptMatchesConversation(legacyReceipt, { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-alpha' }),
    false,
    'Item 19: receiptMatchesConversation must reject legacy receipt',
  )
  assert.equal(
    receiptMatchesActivePrompt(legacyReceipt, 'req-x', 'sid-alpha'),
    false,
    'Item 19: receiptMatchesActivePrompt must reject legacy receipt',
  )
  assert.equal(
    receiptMatchesStructuredRequest(legacyReceipt, { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-alpha', requestId: 'req-x' }),
    false,
    'Item 19: receiptMatchesStructuredRequest must reject legacy receipt',
  )
}

// ============================================================================
// Item 17 + P3 #8: Real React rendering of Claude, Codex, and OpenCode
// structured permission cards with a matching receipt MUST all stop interaction
// (render .convo-ask-receipt and ZERO <button> elements).
// ============================================================================
{
  const matchingReceipt = {
    id: 21,
    session_id: 'sess-sample',
    pane: '%0',
    agent_session: 'sid-alpha',
    instance_id: 'req-x',
    choice_label: 'Allowed',
    verdict: 'allowed',
    evidence_source: 'rpc',
    actor_source: 'rpc',
    username: 'alice',
    created_at: now,
  }
  const cases = [
    {
      name: 'claude_bash',
      request: {
        id: 'req-x',
        agent_kind: 'claude',
        tool_name: 'Bash',
        tool_input: { command: 'ls /home/dev/sample-project' },
        created_at_ms: now,
      },
    },
    {
      name: 'codex_command',
      request: {
        id: 'req-x',
        agent_kind: 'codex',
        tool_name: 'codex.command',
        tool_input: {
          command: 'ls /home/dev/sample-project',
          cwd: '/home/dev/sample-project',
          available_decisions: ['allow', 'deny'],
        },
        created_at_ms: now,
      },
    },
    {
      name: 'opencode_permission',
      request: {
        id: 'req-x',
        agent_kind: 'opencode',
        kind: 'permission',
        tool_name: 'shell',
        tool_input: {
          permission: 'bash',
          patterns: ['ls /home/dev/sample-project'],
          metadata: { command: 'ls /home/dev/sample-project' },
        },
        created_at_ms: now,
      },
    },
  ]

  for (const tc of cases) {
    const html = renderToStaticMarkup(
      React.createElement(StructuredPermissionStack, {
        sessionId: 'sess-sample',
        pane: '%0',
        agentSession: 'sid-alpha',
        requests: [tc.request],
        receipts: [matchingReceipt],
      }),
    )
    assert.ok(
      html.includes('convo-ask-receipt'),
      `Item 17 (${tc.name}): expected read-only .convo-ask-receipt, got html=${html}`,
    )
    assert.equal(
      html.includes('<button'),
      false,
      `Item 17 (${tc.name}): card with matching receipt must not render interactive buttons, got html=${html}`,
    )
  }
}

// ============================================================================
// Item 16 + P3 #8: Async RPC response arriving AFTER switching from session A
// to B must be filtered against the live context ref at arrival time, never
// entering session B's receipts list.
// ============================================================================
{
  const liveCtxRef = { current: { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-alpha' } }
  let receiptsForCurrentView = []
  let resolveRpc
  const inFlightRpc = new Promise((resolve) => {
    resolveRpc = resolve
  })

  // Start RPC while viewing sid-alpha, then switch to sid-beta before RPC resolves.
  const completion = inFlightRpc.then((incomingReceipt) => {
    const applied = applyConfirmedReceiptForLiveContext(receiptsForCurrentView, incomingReceipt, liveCtxRef.current)
    if (applied.accepted) {
      receiptsForCurrentView = applied.next
    }
    return applied.accepted
  })

  liveCtxRef.current = { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-beta' }
  receiptsForCurrentView = []
  resolveRpc({
    id: 31,
    session_id: 'sess-sample',
    pane: '%0',
    agent_session: 'sid-alpha',
    instance_id: 'req-a',
    choice_label: 'Allowed',
    verdict: 'allowed',
    evidence_source: 'rpc',
    actor_source: 'rpc',
    username: 'alice',
    created_at: now,
  })
  const acceptedAfterSwitch = await completion
  assert.equal(acceptedAfterSwitch, false, 'Item 16: late RPC receipt for sid-alpha must be rejected after switching to sid-beta')
  assert.equal(receiptsForCurrentView.length, 0, 'Item 16: sid-beta receipt list must remain empty')

  // Verify receipt matching live sid-beta IS accepted.
  const acceptedForBeta = applyConfirmedReceiptForLiveContext(
    receiptsForCurrentView,
    {
      id: 32,
      session_id: 'sess-sample',
      pane: '%0',
      agent_session: 'sid-beta',
      instance_id: 'req-b',
      choice_label: 'Allowed',
      verdict: 'allowed',
      evidence_source: 'rpc',
      actor_source: 'rpc',
      username: 'alice',
      created_at: now,
    },
    liveCtxRef.current,
  )
  assert.equal(acceptedForBeta.accepted, true, 'Item 16: receipt matching live sid-beta must be accepted')
  assert.equal(acceptedForBeta.next.length, 1)

  const agentsChatSrc = readFileSync(join(srcDir, 'pages', 'AgentsChat.tsx'), 'utf8')
  const structuredPermSrc = readFileSync(join(srcDir, 'terminal', 'structuredPermCard.tsx'), 'utf8')
  const codexPermSrc = readFileSync(join(srcDir, 'terminal', 'codexPermCard.tsx'), 'utf8')
  const opencodePermSrc = readFileSync(join(srcDir, 'terminal', 'opencodePermCard.tsx'), 'utf8')
  assert.ok(
    agentsChatSrc.includes('applyConfirmedReceiptForLiveContext') && agentsChatSrc.includes('receiptCtxRef.current'),
    'Item 16: AgentsChat handleReceiptConfirmed must filter against live receiptCtxRef.current',
  )
  assert.ok(
    structuredPermSrc.includes('liveReceiptCtxRef.current'),
    'Item 16: StructuredPermissionCard must validate async RPC res.receipt against liveReceiptCtxRef.current',
  )
  assert.ok(
    codexPermSrc.includes('liveReceiptCtxRef.current') && opencodePermSrc.includes('liveReceiptCtxRef.current'),
    'Item 16: CodexPermissionCard and OpenCodePermissionCard must validate async RPC res.receipt against liveReceiptCtxRef.current',
  )
}

console.log('test-round3-receipts.mjs: all assertions passed')
