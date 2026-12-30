import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const srcDir = join(here, '..', 'src')

// Stub browser globals before importing components.
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'en-US' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'en-US' } }
globalThis.window = {
  setInterval: () => 1,
  clearInterval: () => {},
  setTimeout: () => 1,
  clearTimeout: () => {},
}

// Minimal stateful React runtime so we can execute REAL function components
// with retained hooks (useState, useRef, useEffect, useCallback, useMemo,
// useContext), trigger actual button onClick handlers, re-render across session
// switches, and resolve deferred RPC Promises asynchronously in Node.
function createStatefulReact() {
  const instances = new Map()
  let activeKey = null
  let hookIdx = 0
  let pendingEffects = []

  function getSlot(key) {
    let slot = instances.get(key)
    if (!slot) {
      slot = { hooks: [], cleanups: [] }
      instances.set(key, slot)
    }
    return slot
  }

  const ReactShim = {
    Fragment: Symbol.for('react.fragment'),
    createContext(defaultValue) {
      return { _currentValue: defaultValue }
    },
    createElement(type, props, ...children) {
      const normalized = { ...(props || {}) }
      if (children.length === 1) normalized.children = children[0]
      else if (children.length > 1) normalized.children = children
      return { type, props: normalized, key: props?.key ?? null }
    },
    useState(init) {
      const slot = getSlot(activeKey)
      const i = hookIdx++
      if (i >= slot.hooks.length) {
        slot.hooks[i] = typeof init === 'function' ? init() : init
      }
      const setState = (next) => {
        const cur = slot.hooks[i]
        slot.hooks[i] = typeof next === 'function' ? next(cur) : next
      }
      return [slot.hooks[i], setState]
    },
    useRef(init) {
      const slot = getSlot(activeKey)
      const i = hookIdx++
      if (i >= slot.hooks.length) {
        slot.hooks[i] = { current: init }
      }
      return slot.hooks[i]
    },
    useEffect(fn, deps) {
      const slot = getSlot(activeKey)
      const i = hookIdx++
      const prev = slot.hooks[i]
      const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))
      slot.hooks[i] = { deps }
      if (changed) {
        pendingEffects.push({ slot, i, fn })
      }
    },
    useCallback(fn, deps) {
      const slot = getSlot(activeKey)
      const i = hookIdx++
      const prev = slot.hooks[i]
      if (!prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))) {
        slot.hooks[i] = { fn, deps }
      }
      return slot.hooks[i].fn
    },
    useMemo(fn, deps) {
      const slot = getSlot(activeKey)
      const i = hookIdx++
      const prev = slot.hooks[i]
      if (!prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))) {
        slot.hooks[i] = { val: fn(), deps }
      }
      return slot.hooks[i].val
    },
    useContext(ctx) {
      return ctx?._currentValue ?? null
    },
  }

  function renderNode(node, path = 'root', seen = new Set()) {
    if (node == null || typeof node === 'boolean' || typeof node === 'string' || typeof node === 'number') {
      return node
    }
    if (Array.isArray(node)) {
      return node.map((child, idx) => renderNode(child, `${path}[${idx}]`, seen))
    }
    if (typeof node.type === 'function') {
      const keyPart = node.key != null ? `k:${node.key}` : `f:${node.type.name || 'anon'}`
      const myKey = `${path}/${keyPart}`
      seen.add(myKey)
      const prevKey = activeKey
      const prevIdx = hookIdx
      activeKey = myKey
      hookIdx = 0
      const out = node.type(node.props || {})
      activeKey = prevKey
      hookIdx = prevIdx
      return renderNode(out, myKey, seen)
    }
    if (node.props && 'children' in node.props) {
      return {
        ...node,
        props: {
          ...node.props,
          children: renderNode(node.props.children, path, seen),
        },
      }
    }
    return node
  }

  function mountAndRender(element) {
    let tree
    for (let pass = 0; pass < 4; pass++) {
      pendingEffects = []
      const seen = new Set()
      tree = renderNode(element, 'root', seen)
      // Unmount component instances whose keys disappeared (matching React key semantics!)
      for (const k of [...instances.keys()]) {
        if (!seen.has(k)) {
          const slot = instances.get(k)
          for (const c of slot.cleanups) {
            if (typeof c === 'function') c()
          }
          instances.delete(k)
        }
      }
      if (pendingEffects.length === 0) break
      const toRun = pendingEffects
      pendingEffects = []
      for (const eff of toRun) {
        if (typeof eff.slot.cleanups[eff.i] === 'function') eff.slot.cleanups[eff.i]()
        eff.slot.cleanups[eff.i] = eff.fn() || null
      }
    }
    return tree
  }

  return { ReactShim, mountAndRender, reset: () => instances.clear() }
}

function collectNodes(tree, pred, out = []) {
  if (tree == null || typeof tree !== 'object') return out
  if (Array.isArray(tree)) {
    for (const c of tree) collectNodes(c, pred, out)
    return out
  }
  if (pred(tree)) out.push(tree)
  if (tree.props && 'children' in tree.props) {
    collectNodes(tree.props.children, pred, out)
  }
  return out
}

function textOf(tree) {
  if (tree == null || typeof tree === 'boolean') return ''
  if (typeof tree === 'string' || typeof tree === 'number') return String(tree)
  if (Array.isArray(tree)) return tree.map(textOf).join('')
  if (tree.props && 'children' in tree.props) return textOf(tree.props.children)
  return ''
}

const stateful = createStatefulReact()
globalThis.__ROUND4_REACT__ = stateful.ReactShim

const reactStubUrl = makeStubUrl(`
const R = globalThis.__ROUND4_REACT__;
export default R;
export const Fragment = R.Fragment;
export const createContext = R.createContext;
export const createElement = R.createElement;
export const useState = R.useState;
export const useRef = R.useRef;
export const useEffect = R.useEffect;
export const useCallback = R.useCallback;
export const useMemo = R.useMemo;
export const useContext = R.useContext;
`)
const jsxStubUrl = makeStubUrl(`
const R = globalThis.__ROUND4_REACT__;
export const Fragment = R.Fragment;
export function jsx(type, props, key) {
  return R.createElement(type, key !== undefined ? { ...props, key } : props);
}
export const jsxs = jsx;
`)

function makeStubUrl(code) {
  return `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`
}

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
  const rewritten = outputText
    .replaceAll(`'react'`, `'${reactStubUrl}'`)
    .replaceAll(`"react"`, `"${reactStubUrl}"`)
    .replaceAll(`'react/jsx-runtime'`, `'${jsxStubUrl}'`)
    .replaceAll(`"react/jsx-runtime"`, `"${jsxStubUrl}"`)
  const url = `data:text/javascript;base64,${Buffer.from(rewritten).toString('base64')}`
  cache.set(key, url)
  return url
}

// Controllable deferred API mock for real component RPC testing.
globalThis.__ROUND4_API_HANDLER__ = async () => {
  throw new Error('no api handler installed')
}
const apiStubUrl = makeStubUrl(`
export class ApiError extends Error {
  constructor(status, code, message, extra) {
    super(message || code);
    this.status = status;
    this.code = code;
    this.extra = extra;
  }
}
export function errorText(e) { return e instanceof Error ? e.message : String(e); }
export async function api(method, path, body) {
  return globalThis.__ROUND4_API_HANDLER__(method, path, body);
}
`)

const i18nUrl = transpileFile(join(srcDir, 'i18n.ts'))
const corraldLogicUrl = transpileFile(join(srcDir, 'corraldLogic.ts'))
const sendTextUrl = transpileFile(join(srcDir, 'terminal', 'sendText.ts'))
const screenDecorUrl = transpileFile(join(srcDir, 'terminal', 'screenDecor.ts'))
const menuUrl = transpileFile(join(srcDir, 'terminal', 'menu.ts'), {
  "'./screenDecor'": `'${screenDecorUrl}'`,
})
const codexAnswerUrl = transpileFile(join(srcDir, 'terminal', 'codexAnswer.ts'), {
  "'./menu'": `'${menuUrl}'`,
  "'../api'": `'${apiStubUrl}'`,
  "'../corraldLogic'": `'${corraldLogicUrl}'`,
  "'./sendText'": `'${sendTextUrl}'`,
})
const askTextUrl = makeStubUrl(`export function choiceText(s) { return { text: s } }`)
const showTermUrl = makeStubUrl(`import R from '${reactStubUrl}'; export const ShowTerminal = R.createContext(null)`)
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

const { codexAnswerWith, NotAsShown } = await import(codexAnswerUrl)
const structuredPermLogic = await import(structuredPermLogicUrl)
const { StructuredPermissionCard, StructuredPermissionStack, ApprovalStatusRow, outcomeTextFor } = await import(structuredPermCardUrl)

// ============================================================================
// Item 6B: codexAnswer.ts must preserve verbatim instance_id (no .trim())
// ============================================================================
{
  const qScreen1 = [
    'Questions 1/1',
    'Pick a color?',
    '› 1. Red',
    '  2. Type your own answer',
    '  enter to submit answer | esc to cancel',
  ].join('\n')
  const qScreen2 = [
    'Questions 1/1',
    'Pick a color?',
    '  1. Red',
    '› 2. Type your own answer',
    '  enter to submit answer | esc to cancel',
  ].join('\n')

  // 1. Direct text submit on selected choice preserves " q " verbatim.
  const sentBodies = []
  await codexAnswerWith(
    {
      key: 't1',
      screen: async () => ({ text: qScreen1, digest: 'd', instance_id: ' q ' }),
      reply: async (body) => {
        sentBodies.push(body)
        return { ok: true }
      },
    },
    { text: qScreen1, digest: 'd', instance_id: ' q ' },
    1,
    'blue',
    () => true,
  )
  assert.equal(sentBodies.length, 1)
  assert.equal(
    sentBodies[0].instance_id,
    ' q ',
    `Item 6B: codexAnswerWith must send verbatim instance_id " q ", got ${JSON.stringify(sentBodies[0].instance_id)}`,
  )

  // 2. Intermediate arrow-key step sends verbatim " q " and rejects trimmed "q" on readback.
  const arrowBodies = []
  let readErr = null
  try {
    await codexAnswerWith(
      {
        key: 't2',
        screen: async () => ({ text: qScreen2, digest: 'd2', instance_id: 'q' }), // trimmed mismatch!
        reply: async (body) => {
          arrowBodies.push(body)
          return { ok: true }
        },
      },
      { text: qScreen1, digest: 'd1', instance_id: ' q ' },
      2,
      'blue',
      () => true,
    )
  } catch (e) {
    readErr = e
  }
  assert.equal(arrowBodies[0]?.instance_id, ' q ', 'Item 6B: arrow step must send verbatim " q "')
  assert.ok(readErr instanceof NotAsShown, `Item 6B: readback returning trimmed "q" for " q " must throw NotAsShown, got ${readErr}`)
}

// ============================================================================
// Item 16 + P3 #8: Real stateful React component test across ALL THREE card
// types (Claude, Codex, OpenCode):
//   1. Render card in session A with request.id = 'x'.
//   2. Click Allow -> RPC Promise stays pending.
//   3. Switch props to session B with same request.id = 'x'.
//   4. Assert B's buttons are enabled BEFORE A resolves.
//   5. Resolve A's RPC with A's receipt -> assert B keeps ALL interactive
//      buttons enabled, does NOT show resolvedStatus or A's receipt, and
//      neither onDone nor onReceiptConfirmed is called for B.
// ============================================================================
{
  const now = Date.now()
  const cardCases = [
    {
      name: 'claude_bash',
      request: {
        id: 'x',
        agent_kind: 'claude',
        tool_name: 'Bash',
        tool_input: { command: 'ls /home/dev/sample-project' },
        created_at_ms: now,
        expires_at_ms: 0,
      },
      matchAllowBtn: (btn) => /allow/i.test(textOf(btn)) && !/deny/i.test(textOf(btn)),
    },
    {
      name: 'codex_command',
      request: {
        id: 'x',
        agent_kind: 'codex',
        tool_name: 'codex.command',
        tool_input: {
          command: 'ls /home/dev/sample-project',
          cwd: '/home/dev/sample-project',
          available_decisions: ['accept', 'decline'],
        },
        created_at_ms: now,
        expires_at_ms: 0,
      },
      matchAllowBtn: (btn) => typeof btn.props?.className === 'string' && btn.props.className.includes('convo-ask-opt'),
    },
    {
      name: 'opencode_permission',
      request: {
        id: 'x',
        agent_kind: 'opencode',
        kind: 'permission',
        tool_name: 'shell',
        tool_input: {
          permission: 'bash',
          patterns: ['ls /home/dev/sample-project'],
          metadata: { command: 'ls /home/dev/sample-project' },
        },
        created_at_ms: now,
        expires_at_ms: 0,
      },
      matchAllowBtn: (btn) => typeof btn.props?.className === 'string' && btn.props.className.includes('convo-ask-opt'),
    },
  ]

  for (const tc of cardCases) {
    stateful.reset()
    let resolveRpc
    globalThis.__ROUND4_API_HANDLER__ = () =>
      new Promise((resolve) => {
        resolveRpc = resolve
      })

    const doneCalls = []
    const receiptCalls = []
    const renderFor = (agentSession) =>
      stateful.mountAndRender(
        stateful.ReactShim.createElement(StructuredPermissionStack, {
          sessionId: 'sess-sample',
          pane: '%0',
          agentSession,
          requests: [tc.request],
          receipts: [],
          onDone: (id, by) => doneCalls.push({ id, by }),
          onReceiptConfirmed: (rec) => receiptCalls.push(rec),
        }),
      )

    // 1. Render session A and click Allow.
    const treeA = renderFor('sid-alpha')
    const btnsA = collectNodes(treeA, (n) => n.type === 'button')
    const allowBtnA = btnsA.find(tc.matchAllowBtn)
    assert.ok(allowBtnA, `${tc.name}: expected Allow button on session A`)
    allowBtnA.props.onClick()
    assert.ok(resolveRpc, `${tc.name}: clicking Allow must start in-flight RPC`)

    // 2. Switch to session B while A's RPC is still pending -> all option buttons enabled!
    const treeB_before = renderFor('sid-beta')
    const decisionBtnsB_before = collectNodes(
      treeB_before,
      (n) => n.type === 'button' && typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-opt'),
    )
    assert.ok(decisionBtnsB_before.length >= 2, `${tc.name}: session B must render >=2 interactive decision buttons`)
    assert.equal(
      decisionBtnsB_before.some((b) => b.props?.disabled === true),
      false,
      `${tc.name}: Item 16: session B decision buttons must NOT be disabled by session A's in-flight RPC`,
    )

    // 3. Resolve session A's late RPC response with A's receipt.
    resolveRpc({
      ok: true,
      id: 'x',
      resolved_by: 'corral',
      receipt: {
        id: 101,
        session_id: 'sess-sample',
        pane: '%0',
        agent_session: 'sid-alpha',
        instance_id: 'x',
        choice_label: 'Allowed',
        verdict: 'allowed',
        evidence_source: 'rpc',
        actor_source: 'rpc',
        username: 'alice',
        created_at: now,
      },
    })
    await new Promise((r) => setImmediate(r))

    // 4. Re-render session B after A's RPC settles.
    const treeB_after = renderFor('sid-beta')
    const decisionBtnsB_after = collectNodes(
      treeB_after,
      (n) => n.type === 'button' && typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-opt'),
    )
    assert.ok(
      decisionBtnsB_after.length >= 2,
      `${tc.name}: Item 16: late RPC from session A must NOT collapse session B's buttons (text=${textOf(treeB_after)})`,
    )
    assert.equal(
      decisionBtnsB_after.some((b) => b.props?.disabled === true),
      false,
      `${tc.name}: Item 16: late RPC from session A must NOT disable session B's buttons`,
    )
    assert.equal(
      doneCalls.length,
      0,
      `${tc.name}: Item 16: late RPC from session A must NOT invoke onDone for session B (got ${JSON.stringify(doneCalls)})`,
    )
    assert.equal(
      receiptCalls.length,
      0,
      `${tc.name}: Item 16: late RPC from session A must NOT invoke onReceiptConfirmed for session B`,
    )

    // 5. Also verify direct in-place prop switch on StructuredPermissionCard
    //    (without key remounting) so internal sameStructuredCardCtx guard +
    //    useEffect reset are independently verified for all 3 card types.
    stateful.reset()
    let resolveInPlace
    globalThis.__ROUND4_API_HANDLER__ = () =>
      new Promise((resolve) => {
        resolveInPlace = resolve
      })
    const inPlaceDone = []
    const inPlaceReceipt = []
    const renderDirect = (agentSession) =>
      stateful.mountAndRender(
        stateful.ReactShim.createElement(StructuredPermissionCard, {
          sessionId: 'sess-sample',
          pane: '%0',
          agentSession,
          request: tc.request,
          externalReceipt: null,
          onDone: (by) => inPlaceDone.push(by),
          onReceiptConfirmed: (rec) => inPlaceReceipt.push(rec),
        }),
      )
    const dTreeA = renderDirect('sid-alpha')
    const dAllowA = collectNodes(dTreeA, (n) => n.type === 'button').find(tc.matchAllowBtn)
    assert.ok(dAllowA, `${tc.name} (in-place): expected Allow button`)
    dAllowA.props.onClick()
    const dTreeB_before = renderDirect('sid-beta')
    const dBtnsB_before = collectNodes(
      dTreeB_before,
      (n) => n.type === 'button' && typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-opt'),
    )
    assert.ok(dBtnsB_before.length >= 2 && !dBtnsB_before.some((b) => b.props?.disabled === true), `${tc.name} (in-place): B buttons must be enabled after switching session`)
    resolveInPlace({ ok: true, id: 'x', resolved_by: 'corral' })
    await new Promise((r) => setImmediate(r))
    const dTreeB_after = renderDirect('sid-beta')
    const dBtnsB_after = collectNodes(
      dTreeB_after,
      (n) => n.type === 'button' && typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-opt'),
    )
    assert.ok(dBtnsB_after.length >= 2 && !dBtnsB_after.some((b) => b.props?.disabled === true), `${tc.name} (in-place): late A RPC must not disable or collapse B`)
    assert.equal(inPlaceDone.length, 0, `${tc.name} (in-place): late A RPC must not call onDone for B`)
    assert.equal(inPlaceReceipt.length, 0, `${tc.name} (in-place): late A RPC must not call onReceiptConfirmed for B`)
  }
}

// ============================================================================
// Part C: Outcome TTL expiration, hide on new message, hide on agent running,
// and card-inline status styling (no bare .convo-ask-sent for answeredHere).
// ============================================================================
{
  const { isPermissionOutcomeActive, isLocalResolvedStatusActive, latestConvoEntryMs, PERM_OUTCOME_TTL_MS } = structuredPermLogic
  assert.equal(typeof isPermissionOutcomeActive, 'function', 'Part C: isPermissionOutcomeActive must be exported')
  assert.equal(typeof isLocalResolvedStatusActive, 'function', 'Part C: isLocalResolvedStatusActive must be exported')
  assert.equal(typeof latestConvoEntryMs, 'function', 'Part C: latestConvoEntryMs must be exported')
  assert.equal(PERM_OUTCOME_TTL_MS, 25_000, 'Part C: PERM_OUTCOME_TTL_MS must match server 25s permOutcomeTTL')

  const baseMs = 1_700_000_000_000
  const allReasons = ['corral', 'terminal', 'to_terminal', 'timeout', 'disconnected', 'closed']
  for (const reason of allReasons) {
    const outcome = { id: 'req-1', tool_name: 'Bash', reason, at_ms: baseMs }
    // Fresh outcome (5s old, no newer message, not running) -> visible.
    assert.equal(
      isPermissionOutcomeActive(outcome, { nowMs: baseMs + 5_000, latestEntryMs: baseMs - 1_000, agentRunning: false }),
      true,
      `Part C (${reason}): fresh outcome within TTL must be visible`,
    )
    // Expired outcome (25s+ old or 12 min old) -> hidden.
    assert.equal(
      isPermissionOutcomeActive(outcome, { nowMs: baseMs + 25_000, latestEntryMs: baseMs - 1_000, agentRunning: false }),
      false,
      `Part C (${reason}): expired outcome at TTL boundary must hide`,
    )
    assert.equal(
      isPermissionOutcomeActive(outcome, { nowMs: baseMs + 12 * 60_000, latestEntryMs: baseMs - 1_000, agentRunning: false }),
      false,
      `Part C (${reason}): 12-minute-old outcome must hide`,
    )
    // New message arrived after at_ms -> immediately hidden even within TTL!
    assert.equal(
      isPermissionOutcomeActive(outcome, { nowMs: baseMs + 2_000, latestEntryMs: baseMs + 500, agentRunning: false }),
      false,
      `Part C (${reason}): outcome must hide immediately when a message newer than at_ms arrives`,
    )
    // Agent entered running state -> immediately hidden!
    assert.equal(
      isPermissionOutcomeActive(outcome, { nowMs: baseMs + 2_000, latestEntryMs: baseMs - 1_000, agentRunning: true }),
      false,
      `Part C (${reason}): outcome must hide immediately when agent enters running state`,
    )
  }

  // latestConvoEntryMs ignores gone entries and extracts max valid timestamp.
  assert.equal(
    latestConvoEntryMs([
      { ts: new Date(baseMs + 1000).toISOString() },
      { ts: new Date(baseMs + 9000).toISOString(), gone: true },
      { ts: new Date(baseMs + 4000).toISOString() },
    ]),
    baseMs + 4000,
    'Part C: latestConvoEntryMs must return max non-gone entry timestamp',
  )

  // Local resolvedStatus follows exact same TTL / new-message / agent-running rules.
  assert.equal(isLocalResolvedStatusActive(baseMs, { nowMs: baseMs + 5_000, latestEntryMs: baseMs - 100, agentRunning: false }), true)
  assert.equal(isLocalResolvedStatusActive(baseMs, { nowMs: baseMs + 25_000, latestEntryMs: baseMs - 100, agentRunning: false }), false)
  assert.equal(isLocalResolvedStatusActive(baseMs, { nowMs: baseMs + 1_000, latestEntryMs: baseMs + 10, agentRunning: false }), false)
  assert.equal(isLocalResolvedStatusActive(baseMs, { nowMs: baseMs + 1_000, latestEntryMs: baseMs - 100, agentRunning: true }), false)

  // Card-local resolvedStatus renders with card-inline .convo-ask-receipt styling
  // (with icon, NOT bare .convo-ask-sent) and hides when a newer message arrives
  // or the agent enters running state!
  stateful.reset()
  globalThis.__ROUND4_API_HANDLER__ = async () => ({ ok: true, id: 'req-c1', resolved_by: 'corral' })
  const reqC1 = {
    id: 'req-c1',
    agent_kind: 'claude',
    tool_name: 'Bash',
    tool_input: { command: 'ls /home/dev/sample-project' },
    created_at_ms: Date.now(),
    expires_at_ms: 0,
  }
  const renderCard = (extraProps = {}) =>
    stateful.mountAndRender(
      stateful.ReactShim.createElement(StructuredPermissionStack, {
        sessionId: 'sess-sample',
        pane: '%0',
        agentSession: 'sid-alpha',
        requests: [reqC1],
        receipts: [],
        ...extraProps,
      }),
    )

  const t0 = renderCard()
  const allowBtn = collectNodes(t0, (n) => n.type === 'button').find((b) => /allow/i.test(textOf(b)))
  assert.ok(allowBtn, 'Part C: expected Allow button')
  allowBtn.props.onClick()
  await new Promise((r) => setImmediate(r))

  const tResolved = renderCard({ latestEntryMs: Date.now() - 5_000, agentRunning: false })
  const statusEl = collectNodes(tResolved, (n) => typeof n.props?.className === 'string' && n.props.className.includes('convo-ask-receipt'))
  assert.ok(statusEl.length > 0, 'Part C: resolvedStatus must render with card-inline .convo-ask-receipt styling (not bare .convo-ask-sent)')
  const statusIcons = collectNodes(statusEl[0], (n) => n.type === 'svg')
  assert.ok(statusIcons.length > 0, 'Part C: card-inline status row must include an SVG icon')

  // Newer message arrives -> card-local resolvedStatus immediately hides!
  const tNewMsg = renderCard({ latestEntryMs: Date.now() + 5_000, agentRunning: false })
  assert.equal(textOf(tNewMsg).trim(), '', 'Part C: card-local resolvedStatus must hide when a newer message arrives')

  // Agent enters running state -> card-local resolvedStatus immediately hides!
  const tRunning = renderCard({ latestEntryMs: Date.now() - 5_000, agentRunning: true })
  assert.equal(textOf(tRunning).trim(), '', 'Part C: card-local resolvedStatus must hide when agent enters running state')

  // StructuredPermissionStack passes doneCtx so AgentsChat's handlePermDone can
  // reject late callbacks after a session switch via sameStructuredSessionCtx.
  const { sameStructuredSessionCtx, resolveActivePermissionOutcome } = structuredPermLogic
  assert.equal(typeof sameStructuredSessionCtx, 'function', 'Item 16: sameStructuredSessionCtx must be exported')
  assert.equal(typeof resolveActivePermissionOutcome, 'function', 'Part C: resolveActivePermissionOutcome must be exported')
  assert.equal(
    sameStructuredSessionCtx(
      { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-alpha' },
      { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-beta' },
    ),
    false,
    'Item 16: sameStructuredSessionCtx must reject different agentSession on same pane',
  )
  assert.equal(
    sameStructuredSessionCtx(
      { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-beta' },
      { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-beta' },
    ),
    true,
    'Item 16: sameStructuredSessionCtx must accept matching session/pane/agentSession',
  )

  // Verify StructuredPermissionStack invokes onDone with 3rd arg doneCtx matching the card's session.
  stateful.reset()
  const capturedDone = []
  globalThis.__ROUND4_API_HANDLER__ = async () => ({ ok: true, id: 'req-c2', resolved_by: 'corral' })
  const reqC2 = {
    id: 'req-c2',
    agent_kind: 'claude',
    tool_name: 'Bash',
    tool_input: { command: 'echo ok' },
    created_at_ms: Date.now(),
    expires_at_ms: 0,
  }
  const tCtx = stateful.mountAndRender(
    stateful.ReactShim.createElement(StructuredPermissionStack, {
      sessionId: 'sess-sample',
      pane: '%0',
      agentSession: 'sid-alpha',
      requests: [reqC2],
      receipts: [],
      onDone: (id, by, ctx) => capturedDone.push({ id, by, ctx }),
    }),
  )
  const allowC2 = collectNodes(tCtx, (n) => n.type === 'button').find((b) => /allow/i.test(textOf(b)))
  assert.ok(allowC2, 'Item 16: expected Allow button for doneCtx test')
  allowC2.props.onClick()
  await new Promise((r) => setImmediate(r))
  assert.equal(capturedDone.length, 1, 'Item 16: onDone must fire once for active session')
  assert.deepEqual(
    capturedDone[0],
    {
      id: 'req-c2',
      by: 'corral',
      ctx: { sessionId: 'sess-sample', pane: '%0', agentSession: 'sid-alpha' },
    },
    'Item 16: StructuredPermissionStack must pass card context to onDone',
  )

  // resolveActivePermissionOutcome filters expired, superseded, and running outcomes
  // (used directly by conversation.ts convoFromKept and setConvo).
  const outFresh = { id: 'o-1', tool_name: 'Bash', reason: 'corral', at_ms: baseMs }
  const outRetained = resolveActivePermissionOutcome(outFresh, { ...outFresh }, {
    nowMs: baseMs + 4_000,
    latestEntryMs: baseMs - 500,
    agentRunning: false,
  })
  assert.equal(outRetained, outFresh, 'Part C: resolveActivePermissionOutcome preserves object identity while active')
  assert.equal(
    resolveActivePermissionOutcome(outFresh, { ...outFresh }, {
      nowMs: baseMs + 25_000,
      latestEntryMs: baseMs - 500,
      agentRunning: false,
    }),
    undefined,
    'Part C: resolveActivePermissionOutcome drops expired outcome at 25s TTL',
  )
  assert.equal(
    resolveActivePermissionOutcome(outFresh, { ...outFresh }, {
      nowMs: baseMs + 2_000,
      latestEntryMs: baseMs + 1,
      agentRunning: false,
    }),
    undefined,
    'Part C: resolveActivePermissionOutcome drops outcome once a newer entry arrives',
  )
  assert.equal(
    resolveActivePermissionOutcome(outFresh, { ...outFresh }, {
      nowMs: baseMs + 2_000,
      latestEntryMs: baseMs - 500,
      agentRunning: true,
    }),
    undefined,
    'Part C: resolveActivePermissionOutcome drops outcome once agent is running',
  )

  // Verify ApprovalStatusRow renders card-inline .convo-ask-receipt (and .is-warn for fallbacks)
  // with SVG icon for every outcome family (answeredHere, answeredTerminal, movedToTerminal, fallback*).
  for (const [reason, expectWarn] of [
    ['corral', false],
    ['terminal', false],
    ['to_terminal', true],
    ['timeout', true],
    ['disconnected', true],
    ['closed', true],
  ]) {
    stateful.reset()
    const rowTree = stateful.mountAndRender(
      stateful.ReactShim.createElement(ApprovalStatusRow, {
        text: outcomeTextFor({ id: 'o', tool_name: 'Bash', reason, at_ms: baseMs }),
        warn: expectWarn,
      }),
    )
    const rowEls = collectNodes(
      rowTree,
      (n) => typeof n.props?.className === 'string' && n.props.className.split(/\s+/).includes('convo-ask-receipt'),
    )
    assert.equal(rowEls.length, 1, `Part C (${reason}): ApprovalStatusRow must render .convo-ask-receipt`)
    assert.equal(
      rowEls[0].props.className.split(/\s+/).includes('is-warn'),
      expectWarn,
      `Part C (${reason}): expected is-warn=${expectWarn}`,
    )
    assert.ok(
      collectNodes(rowEls[0], (n) => n.type === 'svg').length > 0,
      `Part C (${reason}): ApprovalStatusRow must render an SVG icon`,
    )
  }
}

console.log('test-round4-receipts.mjs: all assertions passed')
