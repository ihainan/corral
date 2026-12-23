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
globalThis.document = { documentElement: { lang: currentLang }, hidden: false }
globalThis.window = { setTimeout, clearTimeout }

const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')
const i18n = await import(toDataUrl(i18nSrc))

const agySlashSrc = readFileSync(fileURLToPath(new URL('../src/terminal/agySlash.ts', import.meta.url)), 'utf8')
const agySlash = await import(toDataUrl(agySlashSrc))

const roLogicSrc = readFileSync(fileURLToPath(new URL('../src/terminal/readonlyApprovalLogic.ts', import.meta.url)), 'utf8')
const roLogic = await import(toDataUrl(roLogicSrc))

const livePolicySrc = readFileSync(fileURLToPath(new URL('../src/terminal/liveTerminalPolicy.ts', import.meta.url)), 'utf8')
const livePolicy = await import(toDataUrl(livePolicySrc))

const screenDecorSrc = readFileSync(fileURLToPath(new URL('../src/terminal/screenDecor.ts', import.meta.url)), 'utf8')
const screenDecorUrl = toDataUrl(screenDecorSrc)

const menuSrc = readFileSync(fileURLToPath(new URL('../src/terminal/menu.ts', import.meta.url)), 'utf8')
const menu = await import(toDataUrl(menuSrc.replace(/from '\.\/screenDecor'/g, `from '${screenDecorUrl}'`)))

const approvalReceiptSrc = readFileSync(fileURLToPath(new URL('../src/terminal/approvalReceiptLogic.ts', import.meta.url)), 'utf8')
const approvalReceipt = await import(toDataUrl(approvalReceiptSrc))

const replyDialogSrc = readFileSync(fileURLToPath(new URL('../src/terminal/ReplyDialog.tsx', import.meta.url)), 'utf8')
const agentsChatSrc = readFileSync(fileURLToPath(new URL('../src/pages/AgentsChat.tsx', import.meta.url)), 'utf8')
const convoSrc = readFileSync(fileURLToPath(new URL('../src/terminal/Conversation.tsx', import.meta.url)), 'utf8')
const cssSrc = readFileSync(fileURLToPath(new URL('../src/styles/terminal.css', import.meta.url)), 'utf8')

// 1. Tier A slash command routing.
assert.deepEqual(agySlash.classifyAgySlashCommand('/model'), { tier: 'A', action: 'open_runs', kind: 'model' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/model gemini-4-neon-high'), {
  tier: 'A',
  action: 'pick_model',
  model: 'gemini-4-neon-high',
})
assert.deepEqual(agySlash.classifyAgySlashCommand('/effort'), { tier: 'A', action: 'open_runs', kind: 'effort' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/thinking'), { tier: 'A', action: 'open_runs', kind: 'effort' })
for (const eff of ['none', 'low', 'medium', 'high', 'xhigh', 'max']) {
  assert.deepEqual(agySlash.classifyAgySlashCommand(`/effort ${eff.toUpperCase()}`), {
    tier: 'A',
    action: 'pick_effort',
    effort: eff,
  })
  assert.deepEqual(agySlash.classifyAgySlashCommand(`/thinking ${eff}`), {
    tier: 'A',
    action: 'pick_effort',
    effort: eff,
  })
}
assert.deepEqual(agySlash.classifyAgySlashCommand('/effort ultra'), {
  tier: 'A',
  action: 'invalid_effort',
  rawArg: 'ultra',
})
assert.deepEqual(agySlash.classifyAgySlashCommand('/mode'), { tier: 'A', action: 'open_runs', kind: 'mode' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/mode auto'), { tier: 'A', action: 'pick_mode', mode: 'auto' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/mode plan'), { tier: 'A', action: 'pick_mode', mode: 'plan' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/mode default'), { tier: 'A', action: 'pick_mode', mode: 'default' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/mode accept-edits'), { tier: 'A', action: 'pick_mode', mode: 'acceptEdits' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/mode acceptEdits'), { tier: 'A', action: 'pick_mode', mode: 'acceptEdits' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/mode bogus'), {
  tier: 'A',
  action: 'invalid_mode',
  rawArg: 'bogus',
})
// Bare /plan switches mode; /plan <task> MUST pass through!
assert.deepEqual(agySlash.classifyAgySlashCommand('/plan'), { tier: 'A', action: 'pick_mode', mode: 'plan' })
assert.deepEqual(agySlash.classifyAgySlashCommand('/plan refactor auth module'), { tier: 'passthrough' })

for (const cmd of ['/usage', '/credits', '/quota', '/context', '/stats', '/status']) {
  assert.deepEqual(agySlash.classifyAgySlashCommand(cmd), { tier: 'A', action: 'open_runs', kind: 'ctx' }, `${cmd} -> ctx`)
}
for (const cmd of ['/tasks', '/agents']) {
  assert.deepEqual(agySlash.classifyAgySlashCommand(cmd), { tier: 'A', action: 'open_runs', kind: 'side' }, `${cmd} -> side`)
}
assert.deepEqual(agySlash.classifyAgySlashCommand('/resume'), { tier: 'A', action: 'host_history' })

// 2. Tier B headless commands + rebind.
assert.deepEqual(agySlash.classifyAgySlashCommand('/clear'), {
  tier: 'B',
  command: '/clear',
  commandName: '/clear',
  rebindAfter: true,
})
assert.deepEqual(agySlash.classifyAgySlashCommand('/new'), {
  tier: 'B',
  command: '/new',
  commandName: '/new',
  rebindAfter: true,
})
assert.deepEqual(agySlash.classifyAgySlashCommand('/compact'), {
  tier: 'B',
  command: '/compact',
  commandName: '/compact',
  rebindAfter: false,
})
assert.deepEqual(agySlash.classifyAgySlashCommand('/rename Phase 2 Polish'), {
  tier: 'B',
  command: '/rename Phase 2 Polish',
  commandName: '/rename',
  rebindAfter: false,
})
// Bare /rename without title falls through to Tier C.
assert.deepEqual(agySlash.classifyAgySlashCommand('/rename'), { tier: 'C' })

// 3. Tier C interactive TUI commands & normal messages.
for (const cmd of ['/rewind', '/permissions', '/config', '/mcp', '/hooks', '/skills', '/diff', '/help', '/theme', '/vim']) {
  assert.deepEqual(agySlash.classifyAgySlashCommand(cmd), { tier: 'C' }, `${cmd} -> Tier C`)
}
assert.deepEqual(agySlash.classifyAgySlashCommand('hello world'), { tier: 'passthrough' })

// 4. Readonly unlock for agy (Devin stays unconditionally readonly).
assert.equal(roLogic.shouldShowReadonlyApproval('devin', null), true)
assert.equal(roLogic.shouldShowReadonlyApproval('agy', null), false)
assert.equal(roLogic.shouldShowReadonlyApproval('agy', { approval_readonly: false }), false)
assert.equal(roLogic.shouldShowReadonlyApproval('agy', { approval_readonly: true, approval_readonly_reason: 'amend_active' }), true)
assert.equal(roLogic.shouldShowReadonlyApproval('agy', { approval_readonly: true, approval_readonly_reason: 'expanded_view' }), true)
assert.equal(roLogic.shouldShowReadonlyApproval('agy', { approval_readonly: true, approval_readonly_reason: 'ambiguous_call_id' }), true)

// 5. Security warning extraction, Write-in detection, intermediate steps, and steer choices.
const warnText = '🔓 Allow sandbox bypass for command execution?\n⚠️ Confirm the command is safe to run outside the sandbox.\nReason: outside workspace\n› 1. Yes'
const extractedWarn = agySlash.extractAgySecurityWarning(warnText)
assert.match(extractedWarn, /Allow sandbox bypass/)
assert.match(extractedWarn, /Confirm the command is safe/)
assert.match(extractedWarn, /Reason: outside workspace/)
assert.equal(agySlash.extractAgySecurityWarning('Run this command?\n  ls\n› 1. Yes'), '')

assert.equal(agySlash.isAgyWriteInOpen('Question 1/2: Env\n  1. A\n› 2. Write-in\n  Your answer:\n  > '), true)
assert.equal(agySlash.isAgyWriteInOpen('Question 1/2: Env\n› 1. A\n  2. Write-in'), false)

assert.equal(agySlash.isAgySteerChoice('No, and tell Antigravity CLI what to do differently'), true)
assert.equal(agySlash.isAgySteerChoice('2. No, and tell Antigravity CLI what to do differently'), true)
assert.equal(agySlash.isAgySteerChoice('Yes, run command'), false)

assert.equal(
  agySlash.isAgyIntermediateReply('Question 1/2: Pick env\n› 1. Staging\n  2. Write-in', { keys: ['1'], choice: 'Staging' }),
  true,
  'Question 1/2 is intermediate',
)
assert.equal(
  agySlash.isAgyIntermediateReply('Question\n› 1. Staging\n  2. Write-in', { keys: ['2'], choice: 'Write-in' }),
  true,
  'clicking Write-in is intermediate',
)
assert.equal(
  agySlash.isAgyIntermediateReply('Question 2/2: Checks\n› 1. [ ] API\n  2. [ ] Web\n  Submit All', { keys: ['1'], choice: 'API' }),
  true,
  'checkbox digit toggle is intermediate',
)
assert.equal(
  agySlash.isAgyIntermediateReply('Question 2/2: Checks\n› 1. [x] API\n  2. [ ] Web\n  Submit All', { keys: ['down', 'down', 'enter'], choice: 'Submit All' }),
  false,
  'Submit All on Question 2/2 is final',
)
assert.equal(
  agySlash.isAgyIntermediateReply('Run this command?\n  echo hi\n› 1. Yes', { keys: ['1'], choice: 'Yes' }),
  false,
  'permission digit 1 is final',
)

// 6. Top-level blocker policy for workspace_trust and auth_required.
assert.equal(livePolicy.isLiveReason('workspace_trust'), true)
assert.equal(livePolicy.isLiveReason('auth_required'), true)
assert.equal(livePolicy.decideLiveTerminal({ code: 'workspace_trust', agent: 'agy', hasBind: true }), 'open')
assert.equal(livePolicy.decideLiveTerminal({ code: 'auth_required', agent: 'agy', hasBind: true }), 'open')
assert.equal(livePolicy.liveTerminalNoteKey('workspace_trust'), 'panel.why.workspaceTrust')
assert.equal(livePolicy.liveTerminalNoteKey('auth_required'), 'panel.why.authRequired')
assert.equal(livePolicy.composerBlockKey('workspace_trust'), 'agents.blocked.workspaceTrust')
assert.equal(livePolicy.composerBlockKey('auth_required'), 'agents.blocked.authRequired')

// 7. Static wiring verification: file-edit Esc guard, security warning banner (no border-left > 1px),
//    openRunsRequest forwarding, and composer focus wiring.
assert.match(menuSrc, /matchWrappedAgyEscDisabledFooter[\s\S]*matchAgyDialogHeaderAt[\s\S]*cat === 'file_edit'[\s\S]*Accept this file edit\\\?/, 'menu.ts escActionOf must guard file-edit Esc in active block')
assert.equal(
  menu.escActionOf('Accept this file edit?\n› 1. Yes, accept edit\n  2. No, reject edit', 'agy'),
  'none',
  'escActionOf must return none for Accept this file edit? even without footer',
)
assert.match(replyDialogSrc, /convo-ask-security-warn/, 'ReplyDialog.tsx must render security warning banner')
assert.match(replyDialogSrc, /target\.agent === 'agy' && !agyWriteInOpen/, 'InlineReply must hide raw free-text input unless Your answer: is open')
assert.match(replyDialogSrc, /onFocusComposer/, 'InlineReply must support onFocusComposer for steering denial')
assert.match(agentsChatSrc, /classifyAgySlashCommand/, 'AgentsChat.tsx must wire classifyAgySlashCommand')
assert.match(agentsChatSrc, /openRunsRequest=\{openRunsReq\}/, 'AgentsChat.tsx must pass openRunsRequest to ConversationView')
assert.match(convoSrc, /openRunsRequest\?:/, 'Conversation.tsx must accept and forward openRunsRequest')
const secWarnCssMatch = cssSrc.match(/\.convo-ask-security-warn\s*\{[^}]*\}/)
assert.ok(secWarnCssMatch, 'terminal.css must style .convo-ask-security-warn')
assert.doesNotMatch(secWarnCssMatch[0], /border-left\s*:\s*[2-9]px|inset\s+[^;]*box-shadow/i, 'security warning banner must not use coarse side stripe')
assert.match(secWarnCssMatch[0], /var\(--danger\)/, 'security warning banner must use --danger')
assert.match(secWarnCssMatch[0], /var\(--danger-soft\)/, 'security warning banner must use --danger-soft')
assert.match(secWarnCssMatch[0], /var\(--line\)/, 'security warning banner must use --line')
assert.doesNotMatch(secWarnCssMatch[0], /var\(--err\)|var\(--border\)/, 'security warning banner must not use nonexistent --err/--border')

// 8. Round 2 (P0-5): Real agy 1.6.1 ToolConfirmationModel layout (preview + Reason: outside workspace ABOVE question).
{
  const realEditScr = [
    'A much wider earlier log line that exceeds the forty-four char divider length by far so widest > rule width',
    '────────────────────────────────────────────',
    '  Edit: /repo/internal/convo/agy_binding.go  +3 -1',
    '  + // see README.md',
    '  + console.log(user.name)',
    '  Reason: outside workspace',
    'Accept this file edit?',
    '› 1. Yes, accept edit',
    '  2. No, reject edit',
    'Esc disabled during file edits — press 1 to accept or 2 to reject.',
    '────────── 42% · 84k/200k ctx ──────────',
    'Press up to edit queued messages                                     auto · Gemini 4 Neon · high',
  ].join('\n')

  const opts = menu.choices(realEditScr, 'agy')
  assert.equal(opts.length, 2, 'choices(agy) parses file-edit options above ActiveItems/queued status bar')
  assert.equal(opts[0].keys, undefined, 'agy numbered option 1 must send direct digit (no arrow/enter keys)')
  assert.equal(opts[1].keys, undefined, 'agy numbered option 2 must send direct digit (no arrow/enter keys)')
  assert.equal(menu.escActionOf(realEditScr), 'none', 'escActionOf disables Esc on file edit')
  assert.equal(menu.question(realEditScr), 'Accept this file edit?', 'question() extracts confirmation heading')
  const reg = menu.promptRegion(realEditScr)
  assert.equal(reg.found, true, 'promptRegion finds real agy 1.6.1 dialog')
  const regText = reg.lines.join('\n')
  assert.match(regText, /Edit: \/repo\/internal\/convo\/agy_binding\.go/, 'promptRegion keeps preview above question')
  assert.match(regText, /Reason: outside workspace/, 'promptRegion keeps Reason: outside workspace above question')
  assert.doesNotMatch(regText, /much wider earlier log line/, 'promptRegion excludes output above top divider')
  assert.doesNotMatch(regText, /Press up to edit queued messages/, 'promptRegion strips trailing queued status bar')
}

// 9. Round 2 (P1-10): menu.choices(text, 'agy') on Question 1/2, real agy 1.6.1 multi-select without Submit row,
//    multi-select with Submit All row, and Write-in open screen.
{
  const q1Scr = [
    'Question 1/2: Pick environment',
    '› 1. Staging',
    '  2. Production',
    '  3. Write-in',
    'Enter Select · ← Back · → Next · Esc Skip',
  ].join('\n')
  const q1Opts = menu.choices(q1Scr, 'agy')
  assert.equal(q1Opts.length, 3, 'Question 1/2 parses 3 options with ← Back · → Next footer')
  assert.ok(q1Opts.every((o) => o.keys === undefined), 'Question 1/2 options use direct digit keys')
  assert.equal(menu.escActionOf(q1Scr), 'skip', 'Question 1/2 Esc action is skip')

  const multiNoSubmit = [
    '── Question ──',
    'Select modules to test',
    '› 1. [x] API',
    '  2. [ ] Web',
    '  3. Write-in',
    '↑/↓ Navigate · Space Toggle · Enter Submit',
  ].join('\n')
  const mNoSubOpts = menu.choices(multiNoSubmit, 'agy')
  assert.equal(mNoSubOpts.length, 3, 'agy 1.6.1 multi-select without Submit row parses 3 options')
  assert.ok(mNoSubOpts.every((o) => o.keys === undefined), 'multi-select numbered rows use direct digit keys')
  assert.equal(
    agySlash.isAgyIntermediateReply(multiNoSubmit, { keys: ['enter'], choice: '[x] API' }),
    false,
    'Enter on checked option in agy 1.6.1 multi-select (no Submit row) is final',
  )
  assert.equal(
    agySlash.isAgyIntermediateReply(multiNoSubmit, { keys: ['enter'], choice: 'Write-in' }),
    true,
    'Enter on Write-in row is intermediate',
  )

  const multiWithSubmit = [
    'Question 2/2: Select checks',
    '› 1. [x] Unit',
    '  2. [ ] Lint',
    '  Submit All',
    'Space Toggle · Enter Submit All · ← Back · Esc Skip',
  ].join('\n')
  const mSubOpts = menu.choices(multiWithSubmit, 'agy')
  assert.equal(mSubOpts.length, 3, 'multi-select with Submit All parses 2 checkboxes + Submit All')
  assert.equal(mSubOpts[0].keys, undefined, 'checkbox option 1 uses direct digit')
  assert.equal(mSubOpts[1].keys, undefined, 'checkbox option 2 uses direct digit')
  assert.deepEqual(mSubOpts[2].keys, ['down', 'down', 'enter'], 'Submit All row uses arrow + enter')

  const writeInOpenScr = [
    '── Question ──',
    'Select modules to test',
    '  1. [x] API',
    '  2. [ ] Web',
    '› 3. Write-in',
    '  Your answer:',
    '  > ',
    'Enter Submit · Esc Cancel',
  ].join('\n')
  assert.deepEqual(menu.choices(writeInOpenScr, 'agy'), [], 'choices(agy) returns [] while Your answer: is open')
  assert.equal(
    agySlash.isAgyIntermediateReply(writeInOpenScr, { text: 'custom-mod' }),
    false,
    'single/last-question multi-select Write-in text submit is final',
  )
  const q1MultiWriteIn = writeInOpenScr.replace('── Question ──', 'Question 1/2: Select modules to test')
  assert.equal(
    agySlash.isAgyIntermediateReply(q1MultiWriteIn, { text: 'custom-mod' }),
    true,
    'Question 1/2 multi-select Write-in text submit is intermediate',
  )
}

// 10. Round 2 (P1-10 + P1-11): Real InlineReply render & interaction assertions for multi-select submit button,
//     clean Write-in UI (no askUnread / no bare Press Enter / Esc Back), and active-tab focus isolation.
{
  function extractDecl(src, name) {
    const sf = ts.createSourceFile('ReplyDialog.tsx', src, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    for (const st of sf.statements) {
      if ((ts.isFunctionDeclaration(st) || ts.isClassDeclaration(st)) && st.name?.text === name) {
        const raw = src.slice(st.getStart(sf), st.getEnd()).replace(/^export\s+/, '')
        return ts.transpileModule(raw, {
          compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022, jsx: ts.JsxEmit.React },
        }).outputText
      }
    }
    throw new Error(`decl not found: ${name}`)
  }

  function makeRunner() {
    let states = []
    let refs = []
    let effects = []
    let si = 0
    let ri = 0
    let ei = 0
    let dirty = false
    const hooks = {
      useState(init) {
        const idx = si++
        if (states.length <= idx) states[idx] = typeof init === 'function' ? init() : init
        const set = (v) => {
          const next = typeof v === 'function' ? v(states[idx]) : v
          if (!Object.is(next, states[idx])) {
            states[idx] = next
            dirty = true
          }
        }
        return [states[idx], set]
      },
      useRef(init) {
        const idx = ri++
        if (refs.length <= idx) refs[idx] = { current: init }
        return refs[idx]
      },
      useEffect(fn, deps) {
        const idx = ei++
        const prev = effects[idx]
        const changed = !prev || !deps || !prev.deps || deps.length !== prev.deps.length || deps.some((d, j) => !Object.is(d, prev.deps[j]))
        effects[idx] = { fn, deps, changed, cleanup: prev?.cleanup }
      },
      useLayoutEffect() {},
      useContext(ctx) {
        return ctx?._currentValue
      },
    }
    return {
      hooks,
      refs,
      renderOnce(fn) {
        let tree
        for (let pass = 0; pass < 8; pass++) {
          si = 0
          ri = 0
          ei = 0
          dirty = false
          tree = fn()
          for (const eff of effects) {
            if (eff && eff.changed) {
              eff.changed = false
              if (typeof eff.cleanup === 'function') eff.cleanup()
              eff.cleanup = eff.fn()
            }
          }
          if (!dirty) break
        }
        return tree
      },
      cleanup() {
        for (const eff of effects) if (typeof eff?.cleanup === 'function') eff.cleanup()
      },
    }
  }

  function findButtons(node, acc = []) {
    if (!node || typeof node !== 'object') return acc
    if (Array.isArray(node)) {
      for (const c of node) findButtons(c, acc)
      return acc
    }
    if (node.type === 'button') acc.push(node)
    if (node.props?.children) findButtons(node.props.children, acc)
    return acc
  }

  const loadInline = (hooks) => {
    const code = [
      extractDecl(replyDialogSrc, 'escLabelKey'),
      extractDecl(replyDialogSrc, 'escActionLabel'),
      extractDecl(replyDialogSrc, 'useReply'),
      extractDecl(replyDialogSrc, 'useConfirm'),
      extractDecl(replyDialogSrc, 'InlineReply'),
    ].join('\n')
    return new Function('env', `with (env) {\n${code}\nreturn { InlineReply }\n}`)({
      React,
      Fragment: React.Fragment,
      ...hooks,
      t: i18n.t,
      relTime: () => '',
      ApiError: class extends Error {},
      errorText: (e) => String(e),
      isCorraldUnknownResult: () => false,
      isPaneOwnershipErrorCode: () => false,
      readSessionsNow: () => {},
      useToast: () => () => {},
      useWhenGone: () => ({ back() {}, gone() {} }),
      getReplyDraft: () => '',
      keepReplyDraft: () => {},
      normalizeInlineText: (s) => s,
      keepShown: (s) => s,
      choices: menu.choices,
      asksQuestion: menu.asksQuestion,
      question: menu.question,
      promptBlock: () => null,
      promptRegion: menu.promptRegion,
      trimPlainLines: (lines) => lines,
      screenColsOf: () => 80,
      ScreenText: ({ lines }) => React.createElement('span', null, lines.join('\n')),
      shownLines: 40,
      isTouchOnly: false,
      folds: () => false,
      isNonToolStartupMenu: () => false,
      terminalOnlyStartupReason: () => null,
      escActionOf: menu.escActionOf,
      codexAsk: () => null,
      codexMenu: () => null,
      codexOptions: () => [],
      codexQuestionKey: () => null,
      devinAsk: () => null,
      readAskScreen: () => ({ kind: 'unknown' }),
      askLead: () => undefined,
      reviewAsDrawn: () => false,
      readNoticeDialog: () => false,
      reportScreenFallback: () => {},
      PanelWindow: () => React.createElement('div', { 'data-panel-window': '1' }),
      LoadError: () => null,
      RotateCw: () => null,
      ShieldAlert: () => null,
      extractAgySecurityWarning: agySlash.extractAgySecurityWarning,
      isAgyWriteInOpen: agySlash.isAgyWriteInOpen,
      isAgyIntermediateReply: agySlash.isAgyIntermediateReply,
      isAgySteerChoice: agySlash.isAgySteerChoice,
      AskHookHint: () => null,
      asksFromScreen: () => false,
      AskPanel: () => null,
      PlanPanel: () => null,
      ReviewPanel: () => null,
      AmendBox: () => null,
      ApprovalStatusRow: ({ text }) => React.createElement('div', null, text),
      ReadonlyApprovalCard: () => React.createElement('div', { 'data-ro': '1' }),
      shouldShowReadonlyApproval: roLogic.shouldShowReadonlyApproval,
      askOn: () => -1,
      planOn: () => false,
      screenCall: () => undefined,
      useDrive: () => ({ busy: false, inFlight: () => false, error: '', unsure: false, refusalCode: '', drive: async () => {} }),
      askRefusalText: (e) => String(e),
      isRefusalRecorded: () => false,
      appendRefusalRecorded: (s) => s,
      useFreshAsk: () => false,
      useAnswerKeys: () => {},
      ShowTerminal: { _currentValue: () => {} },
      isAskCooldownActive: () => false,
      classifyNotWaitingScreen: () => 'dismissed',
      isLocalResolvedStatusActive: () => true,
      receiptMatchesActivePrompt: () => false,
      formatReceiptText: () => '',
      resolveAuthoritativeCommand: () => ({ lines: null, fromLog: false }),
      agentName: () => 'Antigravity',
      choiceText: (s) => ({ text: s, original: '' }),
      lasting: () => '',
      questionText: (s) => s,
      PERM_OUTCOME_TTL_MS: 60000,
    })
  }

  // 10a. Multi-select without Submit row: cursor on [x] API -> sends ['enter']; cursor on Write-in -> sends ['up', 'enter'].
  for (const tc of [
    {
      name: 'cursor_on_option',
      text: '── Question ──\nSelect modules\n› 1. [x] API\n  2. [ ] Web\n  3. Write-in\n↑/↓ Navigate · Space Toggle · Enter Submit',
      wantKeys: ['enter'],
      wantChoice: '[x] API',
    },
    {
      name: 'cursor_on_write_in',
      text: '── Question ──\nSelect modules\n  1. [x] API\n  2. [ ] Web\n› 3. Write-in\n↑/↓ Navigate · Space Toggle · Enter Submit',
      wantKeys: ['up', 'enter'],
      wantChoice: '[ ] Web',
    },
  ]) {
    i18n.setLang('zh-CN')
    const sentPayloads = []
    const runner = makeRunner()
    const { InlineReply } = loadInline(runner.hooks)
    const target = {
      key: `agy-multi-${tc.name}`,
      agent: 'agy',
      screen: () => Promise.resolve({ text: tc.text, digest: 'dig-m', instance_id: 'agy:1:0:AskUserQuestion:deadbeef12345678' }),
      reply: async (body) => {
        sentPayloads.push(body)
      },
    }
    const render = () => runner.renderOnce(() => InlineReply({ target, active: true, held: () => false }))
    render()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    const tree = render()
    const html = renderToStaticMarkup(tree)
    assert.match(html, /提交所选/, `${tc.name}: must render explicit multi-select submit button`)
    const submitBtn = findButtons(tree).find((b) => b.props['data-agy-submit-multi'] === 'true')
    assert.ok(submitBtn, `${tc.name}: submit button element present`)
    submitBtn.props.onClick()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    assert.equal(sentPayloads.length, 1, `${tc.name}: clicked submit once`)
    assert.deepEqual(sentPayloads[0].keys, tc.wantKeys, `${tc.name}: keys`)
    assert.equal(sentPayloads[0].choice, tc.wantChoice, `${tc.name}: choice`)
    runner.cleanup()
  }

  // 10b. Write-in open: clean UI (no askUnread, no Press Enter, has input + Send + Esc back) + hidden tab focus guard.
  {
    i18n.setLang('zh-CN')
    const writeInScr = '── Question ──\nPick env\n  1. Staging\n› 2. Write-in\n  Your answer:\n  > \nEnter Submit · Esc Cancel'
    const runner = makeRunner()
    const { InlineReply } = loadInline(runner.hooks)
    const target = {
      key: 'agy-writein-clean',
      agent: 'agy',
      screen: () => Promise.resolve({ text: writeInScr, digest: 'dig-w', instance_id: 'agy:2:0:AskUserQuestion:deadbeef12345678' }),
      reply: async () => {},
    }
    const render = (active) => runner.renderOnce(() => InlineReply({ target, active, held: () => false }))
    render(false)
    for (let i = 0; i < 6; i++) await Promise.resolve()
    const treeHidden = render(false)
    const htmlHidden = renderToStaticMarkup(treeHidden)
    assert.doesNotMatch(htmlHidden, new RegExp(i18n.t('convo.askUnread')), 'Write-in open must NOT show askUnread warning')
    assert.doesNotMatch(htmlHidden, new RegExp(i18n.t('convo.pressEnter')), 'Write-in open must NOT show bare Press Enter button')
    assert.match(htmlHidden, new RegExp(i18n.t('convo.agyWriteInPlaceholder')), 'Write-in open renders custom input')
    assert.match(htmlHidden, new RegExp(i18n.t('convo.pressEscBack')), 'Write-in open renders Esc back button')
    runner.cleanup()
  }

  // 10c. Static focus isolation assertions (P1-11).
  assert.match(replyDialogSrc, /if\s*\(\s*agyWriteInOpen\s*&&\s*active\s*&&\s*!isTouchOnly\s*\)/, 'InlineReply Write-in focus must be gated by active')
  assert.match(agentsChatSrc, /if\s*\(\s*activeNow\.current\s*\)\s*requestAnimationFrame\(\(\)\s*=>\s*(?:field|composerRef)\.current\?\.focus\(\)\)/, 'AgentsChat onFocusComposer must be gated by activeNow.current')

  // 11. Round 3 (P1-B): Bound agy Question / file-edit cards with target.live MUST NOT degrade to PanelWindow or show askUnread.
  for (const tc of [
    {
      name: 'bound_agy_question_with_live',
      screen: {
        text: 'Question 1/2: Pick environment\n› 1. Staging\n  2. Production\n  3. Write-in\nEnter Select · ← Back · → Next · Esc Skip',
        digest: 'dig-q1-live',
        instance_id: 'agy:10:0:AskUserQuestion:deadbeef12345678',
      },
      wantRegex: /Staging/,
    },
    {
      name: 'bound_agy_file_edit_with_live',
      screen: {
        text: '────────────────────────────────────────────\n  Edit: /repo/main.go  +2 -1\nAccept this file edit?\n› 1. Yes, accept edit\n  2. No, reject edit\nEsc disabled during file edits — press 1 to accept or 2 to reject.',
        digest: 'dig-edit-live',
        instance_id: 'agy:11:0:Edit:deadbeef12345678',
        log_tool_name: 'Edit',
        log_command: '/repo/main.go',
        log_command_kind: 'file',
      },
      wantRegex: /Yes, accept edit/,
    },
    {
      name: 'bound_agy_writein_with_live',
      screen: {
        text: '── Question ──\nPick env\n  1. Staging\n› 2. Write-in\n  Your answer:\n  > \nEnter Submit · Esc Cancel',
        digest: 'dig-wi-live',
        instance_id: 'agy:12:0:AskUserQuestion:deadbeef12345678',
      },
      wantRegex: new RegExp(i18n.t('convo.agyWriteInPlaceholder')),
    },
  ]) {
    i18n.setLang('zh-CN')
    const runner = makeRunner()
    const { InlineReply } = loadInline(runner.hooks)
    const target = {
      key: `agy-live-${tc.name}`,
      agent: 'agy',
      live: { sid: 'sess-1', press: () => ({}) },
      screen: () => Promise.resolve(tc.screen),
      reply: async () => {},
    }
    const render = () => runner.renderOnce(() => InlineReply({ target, active: true, held: () => false }))
    render()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    const html = renderToStaticMarkup(render())
    assert.doesNotMatch(html, /data-panel-window/, `${tc.name}: bound agy card must NOT degrade to PanelWindow`)
    assert.doesNotMatch(html, new RegExp(i18n.t('convo.askUnread')), `${tc.name}: bound agy card must NOT show askUnread`)
    assert.match(html, tc.wantRegex, `${tc.name}: must render native interactive agy UI`)
    runner.cleanup()
  }

  // 12. Round 3 (P1-H): Stale `Your answer:` in top scrollback must NOT hide multi-select Submit button at bottom.
  {
    i18n.setLang('zh-CN')
    const staleHistoryWithMultiBottom = [
      'Question 1/2: Earlier question',
      '  1. Alpha',
      '› 2. Write-in',
      '  Your answer:',
      '  > old-custom-answer',
      'Enter Submit · Esc Cancel',
      '────────────────────────────────────────────',
      'Question 2/2: Select modules',
      '› 1. [x] API',
      '  2. [ ] Web',
      '  3. Write-in',
      '↑/↓ Navigate · Space Toggle · Enter Submit',
      '────────── 30% · 60k/200k ctx ──────────',
      '  auto · Gemini 4 Neon · high',
    ].join('\n')
    assert.equal(
      agySlash.isAgyWriteInOpen(staleHistoryWithMultiBottom),
      false,
      'stale Your answer: in scrollback above active bottom multi-select MUST return false',
    )
    const runner = makeRunner()
    const { InlineReply } = loadInline(runner.hooks)
    const target = {
      key: 'agy-stale-writein-history',
      agent: 'agy',
      live: { sid: 'sess-1', press: () => ({}) },
      screen: () => Promise.resolve({
        text: staleHistoryWithMultiBottom,
        digest: 'dig-stale-wi',
        instance_id: 'agy:13:0:AskUserQuestion:deadbeef12345678',
      }),
      reply: async () => {},
    }
    const render = () => runner.renderOnce(() => InlineReply({ target, active: true, held: () => false }))
    render()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    const html = renderToStaticMarkup(render())
    assert.match(html, /提交所选/, 'multi-select at bottom must render 提交所选 even when history contains old Your answer:')
    assert.doesNotMatch(html, /data-panel-window/, 'must not degrade to PanelWindow')
    runner.cleanup()
  }

  // 13. Round 3 (P1-G): resolveAuthoritativeCommand supports agy log_command_kind ('command' / 'file').
  {
    const cmdRes = approvalReceipt.resolveAuthoritativeCommand({
      screenLogCommand: 'go test ./...',
      screenLogCommandKind: 'command',
      screenLogToolName: 'Bash',
    })
    assert.deepEqual(cmdRes.lines, ['go test ./...'])
    assert.equal(cmdRes.fromLog, true)

    const editRes = approvalReceipt.resolveAuthoritativeCommand({
      screenLogCommand: '/repo/main.go',
      screenLogCommandKind: 'file',
      screenLogToolName: 'Edit',
    })
    assert.equal(editRes.lines, null)
    assert.equal(editRes.filePathTitle, '/repo/main.go')
    assert.equal(editRes.fromLog, false)

    const readRes = approvalReceipt.resolveAuthoritativeCommand({
      screenLogCommand: '/etc/hosts',
      screenLogCommandKind: 'file',
      screenLogToolName: 'Read',
    })
    assert.equal(readRes.lines, null)
    assert.equal(readRes.filePathTitle, undefined)
    assert.equal(readRes.fromLog, false)
  }

  // 14. Round 5 (Real agy 1.6.1 herdr E2E screens): run_command default-mode footer,
  //     Question 1/1 single-question screen, and Write-in... ellipsis handling.
  {
    const realRunCmd = [
      'Requesting permission for:',
      '   touch marker_perm.txt && ls -l marker_perm.txt',
      '',
      'Run this command?',
      '> 1. Yes, run command',
      "  2. Yes, and always allow in this conversation for commands that start with 'touch'",
      "  3. Yes, and always allow for commands that start with 'touch' (Persist to settings.json)",
      '  4. No, cancel',
      '',
      '  ↑/↓ Navigate · tab Amend · ctrl+g edit/expand command',
      'esc to cancel                                                 Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents',
    ].join('\n')

    const runOpts = menu.choices(realRunCmd, 'agy')
    assert.equal(runOpts.length, 4, 'real agy 1.6.1 run_command parses 4 options')
    assert.equal(runOpts[0].label, 'Yes, run command')
    assert.equal(runOpts[3].label, 'No, cancel')
    assert.ok(runOpts.every((o) => o.keys === undefined), 'real agy 1.6.1 run_command options use direct digit keys')
    const runRegion = menu.promptRegion(realRunCmd)
    assert.equal(runRegion.found, true, 'promptRegion finds real agy 1.6.1 run_command')
    assert.doesNotMatch(runRegion.lines.join('\n'), /alt\+\[ agents|⚑ 1 needs you|esc to cancel/, 'promptRegion strips default-mode agy status bar')

    const realSingleAsk = [
      'Question 1/1: 请选择方案',
      '',
      '> 1. Alpha',
      '  2. Beta',
      '  3. Write-in...',
      '',
      '  ↑/↓ Navigate · enter Select · esc Skip',
      'esc to cancel                                          auto · Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents',
    ].join('\n')

    const askOpts = menu.choices(realSingleAsk, 'agy')
    assert.equal(askOpts.length, 3, 'real agy 1.6.1 Question 1/1 parses 3 options')
    assert.deepEqual(askOpts.map((o) => o.label), ['Alpha', 'Beta', 'Write-in...'])
    assert.ok(askOpts.every((o) => o.keys === undefined), 'real agy 1.6.1 Question 1/1 options use direct digit keys')
    assert.equal(menu.escActionOf(realSingleAsk), 'skip', 'real agy 1.6.1 Question 1/1 Esc action is skip')
    assert.equal(
      agySlash.isAgyIntermediateReply(realSingleAsk, { keys: ['1'], choice: 'Alpha' }),
      false,
      'Question 1/1 selecting Alpha is final',
    )
    assert.equal(
      agySlash.isAgyIntermediateReply(realSingleAsk, { keys: ['3'], choice: 'Write-in...' }),
      true,
      'Question 1/1 clicking Write-in... is intermediate',
    )
    assert.equal(
      agySlash.isAgyIntermediateReply(realSingleAsk, { keys: ['3'], choice: 'Write-in…' }),
      true,
      'Question 1/1 clicking Write-in… is intermediate',
    )

    // Multi-select without Submit row when cursor sits on Write-in... -> Submit button moves up then enter.
    i18n.setLang('zh-CN')
    const sentPayloads = []
    const runner = makeRunner()
    const { InlineReply } = loadInline(runner.hooks)
    const multiEllipsisScr = [
      'Question 1/1: Select modules',
      '  1. [x] API',
      '  2. [ ] Web',
      '> 3. Write-in...',
      '  ↑/↓ Navigate · Space Toggle · Enter Submit',
      'esc to cancel                                          auto · Gemini Carbon · high · ⚑ 1 needs you · alt+[ agents',
    ].join('\n')
    const target = {
      key: 'agy-multi-writein-ellipsis',
      agent: 'agy',
      screen: () => Promise.resolve({ text: multiEllipsisScr, digest: 'dig-me', instance_id: 'agy:14:0:AskUserQuestion:deadbeef12345678' }),
      reply: async (body) => {
        sentPayloads.push(body)
      },
    }
    const render = () => runner.renderOnce(() => InlineReply({ target, active: true, held: () => false }))
    render()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    const tree = render()
    const submitBtn = findButtons(tree).find((b) => b.props['data-agy-submit-multi'] === 'true')
    assert.ok(submitBtn, 'multi-select with Write-in... renders explicit submit button')
    submitBtn.props.onClick()
    for (let i = 0; i < 6; i++) await Promise.resolve()
    assert.equal(sentPayloads.length, 1)
    assert.deepEqual(sentPayloads[0].keys, ['up', 'enter'])
    assert.equal(sentPayloads[0].choice, '[ ] Web')
    runner.cleanup()
  }

  // 13. Track 2 (P0-8, P0-11, P1-7): Fail-closed agy returned-draft auto-clear,
  //     paused queue strip wiring, desktop Alt+M shortcut badge, and trailing KindTrouble fallback.
  {
    const interruptDraftSrc = readFileSync(fileURLToPath(new URL('../src/terminal/interruptDraft.ts', import.meta.url)), 'utf8')
    const interruptDraft = await import(toDataUrl(interruptDraftSrc))
    const now = Date.now()
    const recent = { bind: 'pane-1 100 200 sess-1', text: 'printf "a  b"', at: now - 1000, afterSeq: 10, userSeq: 10, round: 3 }

    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'printf "a  b"',
        complete: true,
        truncated: false,
        chevron: '>',
        recent,
        round: 3,
        hasNewInputAfter: false,
        entries: [{ seq: 10, role: 'user', parts: [{ kind: 'text', text: 'printf "a  b"' }] }],
        now,
      }),
      true,
      'exact complete agy returned draft on > prompt passes',
    )

    // Round 2 (P0-7): missing chevron, missing round, or ANY newer user entry (even same text) MUST fail closed!
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'printf "a  b"',
        complete: true,
        truncated: false,
        recent,
        round: 3,
        entries: [{ seq: 10, role: 'user', parts: [{ kind: 'text', text: 'printf "a  b"' }] }],
        now,
      }),
      false,
      'agy missing chevron (undefined) must fail closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'printf "a  b"',
        complete: true,
        truncated: false,
        chevron: '>',
        recent: { ...recent, round: undefined },
        round: 3,
        entries: [{ seq: 10, role: 'user', parts: [{ kind: 'text', text: 'printf "a  b"' }] }],
        now,
      }),
      false,
      'agy missing recent.round must fail closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'printf "a  b"',
        complete: true,
        truncated: false,
        chevron: '>',
        recent,
        round: undefined,
        entries: [{ seq: 10, role: 'user', parts: [{ kind: 'text', text: 'printf "a  b"' }] }],
        now,
      }),
      false,
      'agy missing live round must fail closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'printf "a  b"',
        complete: true,
        truncated: false,
        chevron: '>',
        recent,
        round: 3,
        entries: [
          { seq: 10, role: 'user', parts: [{ kind: 'text', text: 'printf "a  b"' }] },
          { seq: 11, role: 'user', parts: [{ kind: 'text', text: 'printf "a  b"' }] },
        ],
        now,
      }),
      false,
      'agy with newer user turn AFTER interrupt (even identical text) must fail closed',
    )

    // Missing complete=true, truncated, non-">" chevron, whitespace edit, round mismatch,
    // newer input, or newer user turn MUST fail closed.
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({ agent: 'agy', bind: recent.bind, draft: 'printf "a  b"', recent, now }),
      false,
      'agy without complete=true fails closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({ agent: 'agy', bind: recent.bind, draft: 'printf "a  b"', complete: false, recent, now }),
      false,
      'agy with complete=false (folded/attachments) fails closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({ agent: 'agy', bind: recent.bind, draft: 'printf "a  b"', complete: true, truncated: true, chevron: '>', recent, now }),
      false,
      'agy truncated draft fails closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({ agent: 'agy', bind: recent.bind, draft: 'printf "a  b"', complete: true, chevron: '!', recent, now }),
      false,
      'agy bash-mode ! chevron fails closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({ agent: 'agy', bind: recent.bind, draft: 'printf "a b"', complete: true, chevron: '>', recent, now }),
      false,
      'agy whitespace-altered draft fails closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({ agent: 'agy', bind: recent.bind, draft: 'printf "a  b"', complete: true, chevron: '>', recent, round: 4, now }),
      false,
      'agy newer round fails closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({ agent: 'agy', bind: recent.bind, draft: 'printf "a  b"', complete: true, chevron: '>', recent, hasNewInputAfter: true, now }),
      false,
      'agy with new input/queue after interrupt fails closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'printf "a  b"',
        complete: true,
        chevron: '>',
        recent,
        entries: [
          { seq: 11, role: 'user', parts: [{ kind: 'text', text: 'printf "a  b"' }] },
          { seq: 12, role: 'user', parts: [{ kind: 'text', text: 'follow-up' }] },
        ],
        now,
      }),
      false,
      'agy with subsequent user turn fails closed',
    )

    // Round 2 P0-7 residual closure: missing userSeq MUST fail closed and leading/trailing whitespace is preserved (no .trim()).
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'printf "a  b"',
        complete: true,
        truncated: false,
        chevron: '>',
        recent: { ...recent, userSeq: undefined },
        round: 3,
        entries: [],
        now,
      }),
      false,
      'agy missing confirmed userSeq must fail closed',
    )
    assert.equal(
      interruptDraft.isInterruptedReturnedDraft({
        agent: 'agy',
        bind: recent.bind,
        draft: 'A',
        complete: true,
        truncated: false,
        chevron: '>',
        recent: { ...recent, text: ' A' },
        round: 3,
        entries: [{ seq: 10, role: 'user', parts: [{ kind: 'text', text: ' A' }] }],
        now,
      }),
      false,
      'agy leading space " A" must NOT match trimmed "A"',
    )

    // Static wiring checks for P0-8 (structured imagePaths), P1-7 (paused queue, Alt+M, trailingTroubleOf),
    // and Round 2 (P0-7 live refs + no pending fallback/trim, P1-2 PanelWindow agy Esc digest, P1-6 no_log queued display + reconcile).
    assert.match(agentsChatSrc, /sameMessage\(s\.text, p\.text, s\.imagePaths\)/, 'AgentsChat.tsx passes structured imagePaths to sameMessage')
    assert.match(agentsChatSrc, /matchMergedSent\(/, 'AgentsChat.tsx uses matchMergedSent for 1-to-1 merged turn consumption')
    assert.match(agentsChatSrc, /interruptEntriesNow\.current/, 'AgentsChat.tsx uses live interruptEntriesNow ref in interrupt draft check')
    assert.match(agentsChatSrc, /return \{ decision: 'none' \}/, 'AgentsChat.tsx applyLive returns valid LiveDecision none')
    assert.match(agentsChatSrc, /const lastSentText = confirmedUser \? confirmedUserText : ''/, 'AgentsChat.tsx binds recentInterrupt strictly to confirmed user message')
    assert.doesNotMatch(agentsChatSrc, /confirmedUser\?\.parts\.map\([^)]+\)\.join\('\\n'\)\.trim\(\)/, 'AgentsChat.tsx does not .trim() confirmedUserText')
    assert.match(agentsChatSrc, /agy && convo\.status === 'none' && \(convo\.queued\?\.length \?\? 0\) > 0/, 'AgentsChat.tsx reconciles sent queue during agy no_log')
    const convoTsxSrc = readFileSync(new URL('../src/terminal/Conversation.tsx', import.meta.url), 'utf8')
    assert.match(convoTsxSrc, /hasAgyNoLogQueue/, 'Conversation.tsx displays agy queue during no_log status=none')
    assert.doesNotMatch(agentsChatSrc, /decision:\s*'ignore'/, 'AgentsChat.tsx must not return invalid LiveDecision ignore')
    const panelWindowSrc = readFileSync(fileURLToPath(new URL('../src/terminal/PanelWindow.tsx', import.meta.url)), 'utf8')
    assert.match(panelWindowSrc, /agyEscNeedsDigest/, 'PanelWindow.tsx sends digest on agy Esc')
    const convoTsSrc = readFileSync(fileURLToPath(new URL('../src/terminal/conversation.ts', import.meta.url)), 'utf8')
    assert.match(convoTsSrc, /status: 'none'[^\n]*queued/, 'conversation.ts preserves queued on no_log none state')
    assert.match(agentsChatSrc, /trailingTroubleOf\(convo\.entries\)/, 'AgentsChat.tsx maps trailing KindTrouble fallback on bound conversation')
    assert.match(agentsChatSrc, /agy && working \? 'Alt\+M' : undefined/, 'AgentsChat.tsx shows Alt+M sendNowKey on working desktop agy')
    assert.match(convoSrc, /isAgyPausedQueue/, 'Conversation.tsx renders paused queue strip for idle/done agy')
    assert.match(convoSrc, /onSendNow=\{working && !isAgyPausedQueue \? onSendNow : undefined\}/, 'Conversation.tsx disables Alt+M sendNow when agy queue is paused')
  }
}

console.log('test-agy-phase2.mjs: all assertions passed')
