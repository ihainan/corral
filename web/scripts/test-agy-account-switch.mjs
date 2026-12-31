import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

globalThis.__TEST_REACT__ = React

function toDataUrl(tsSource, jsx = false) {
  const { outputText } = ts.transpileModule(
    jsx ? `const React = globalThis.__TEST_REACT__;\n${tsSource}` : tsSource,
    {
      compilerOptions: {
        module: ts.ModuleKind.ESNext,
        target: ts.ScriptTarget.ES2022,
        ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
      },
    },
  )
  return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`
}

// Parse zh-CN i18n table from src/i18n.ts
const i18nRaw = readSrc('../src/i18n.ts')
const zh = new Map()
const en = new Map()
{
  let mode = null
  for (const l of i18nRaw.split('\n')) {
    if (/^const zh\s*=/.test(l)) mode = 'zh'
    else if (/^const en\s*[:=]/.test(l)) mode = 'en'
    else if (/^\}\s*$/.test(l)) mode = null
    const m = /^\s*'([^']+)':\s*(['"])(.*)\2,?\s*$/.exec(l)
    if (m && mode) (mode === 'zh' ? zh : en).set(m[1], m[3].replace(/\\'/g, "'").replace(/\\"/g, '"'))
  }
}

const zhI18nUrl = toDataUrl(`
  const table = ${JSON.stringify(Object.fromEntries(zh))};
  export const getLang = () => 'zh-CN';
  export const relTime = () => '刚刚';
  export const formatDateTime = () => '2026-12-31 12:00';
  export const t = (k, p) => {
    let s = table[k] ?? k;
    if (p) for (const [kk, vv] of Object.entries(p)) s = s.replaceAll('{' + kk + '}', String(vv));
    return s;
  };
`)

const quotaPlanUrl = toDataUrl(readSrc('../src/terminal/quotaPlan.ts'))
const subsUrl = toDataUrl(readSrc('../src/terminal/subscriptions.ts'))
const logicSrc = readSrc('../src/terminal/agyAccountSwitchLogic.ts')
  .replace(/^import type .*\n/gm, '')
  .replace(/'\.\/quotaPlan'/g, JSON.stringify(quotaPlanUrl))
const logicUrl = toDataUrl(logicSrc)
const logic = await import(logicUrl)

// ============================================================================
// 1. Pure logic tests: categorization, busy reasons, shared server, trouble detection
// ============================================================================
{
  const sessions = [
    {
      work_session_id: 'ws-1',
      pane: '%1',
      transport: 'herdr',
      agy_sid: 'agy-1',
      title: 'Idle other session',
      cwd: '/repo/a',
      bound_account: 'old@example.com',
      account_state: 'confirmed',
      idle: true,
      shared_server: true,
    },
    {
      work_session_id: 'ws-2',
      pane: '%2',
      transport: 'acp',
      agy_sid: 'agy-cur',
      title: 'Current idle session',
      cwd: '/repo/cur',
      bound_account: 'OLD@EXAMPLE.COM',
      account_state: 'confirmed',
      idle: true,
      shared_server: false,
    },
    {
      work_session_id: 'ws-3',
      pane: '%3',
      transport: 'tmux',
      agy_sid: 'agy-busy',
      title: 'Busy session',
      cwd: '/repo/busy',
      bound_account: 'old@example.com',
      account_state: 'confirmed',
      idle: false,
      turn_active: true,
      active_subagents: 2,
      bg_cmds: 1,
    },
    {
      work_session_id: 'ws-4',
      pane: '%4',
      transport: 'herdr',
      agy_sid: 'agy-unknown',
      title: 'Legacy session',
      account_state: 'unknown',
      idle: true,
    },
    {
      work_session_id: 'ws-5',
      pane: '%5',
      transport: 'herdr',
      agy_sid: 'agy-already-new',
      title: 'Already on new',
      bound_account: 'new@example.com',
      account_state: 'confirmed',
      idle: true,
    },
  ]

  const cat = logic.categorizeAgySwitchSessions(sessions, 'New@Example.com', 'agy-cur')
  assert.deepEqual(
    cat.idleEligible.map((s) => s.agy_sid),
    ['agy-cur', 'agy-1'],
    'idle eligible sessions should sort currentAgySid first and match bound_account case-insensitively',
  )
  assert.deepEqual(
    cat.busyProtected.map((s) => s.agy_sid),
    ['agy-busy'],
    'busy confirmed old-account sessions must be separated into busyProtected',
  )
  assert.deepEqual(
    cat.unknownAccount.map((s) => s.agy_sid),
    ['agy-unknown'],
    'unknown account_state sessions must not enter idleEligible',
  )
  assert.deepEqual(
    cat.alreadyCurrent.map((s) => s.agy_sid),
    ['agy-already-new'],
    'sessions already bound to new_account must not be restarted',
  )

  const busyReasons = logic.getBusySessionReasons(sessions[2], 0)
  assert.deepEqual(busyReasons, [
    { kind: 'turn' },
    { kind: 'subagents', count: 2 },
    { kind: 'bg_cmds', count: 1 },
  ])

  const sharedBusyReasons = logic.getBusySessionReasons(
    {
      work_session_id: 'ws-6',
      pane: '%6',
      transport: 'herdr',
      agy_sid: 'agy-shared-busy',
      title: 'Shared busy',
      bound_account: 'old@example.com',
      account_state: 'confirmed',
      idle: false,
      shared_server: true,
    },
    2,
  )
  assert.deepEqual(sharedBusyReasons, [{ kind: 'shared_server', count: 2 }])

  assert.equal(
    logic.shouldOfferSharedServerRestart([sessions[0]], { shared_server_running: true, shared_server_active_turns: 0 }),
    true,
    'should offer shared server restart when selected session uses shared server and active turns == 0',
  )
  assert.equal(
    logic.shouldOfferSharedServerRestart([sessions[0]], { shared_server_running: true, shared_server_active_turns: 1 }),
    false,
    'must NOT offer shared server restart when shared_server_active_turns > 0',
  )
  assert.equal(
    logic.shouldOfferSharedServerRestart([sessions[1]], { shared_server_running: true, shared_server_active_turns: 0 }),
    false,
    'must NOT offer shared server restart when selected sessions explicitly have shared_server === false',
  )
  assert.equal(
    logic.shouldOfferSharedServerRestart(
      [
        {
          work_session_id: 'ws-undef',
          pane: '%9',
          transport: 'herdr',
          agy_sid: 'agy-undef',
          title: 'Standalone omitted shared_server',
          bound_account: 'old@example.com',
          account_state: 'confirmed',
          idle: true,
        },
      ],
      { shared_server_running: true, shared_server_active_turns: 0 },
    ),
    false,
    'must NOT offer shared server restart when shared_server is undefined even if preview.shared_server_running is true',
  )
  assert.equal(
    logic.shouldOfferSharedServerRestart([], { shared_server_running: true, shared_server_active_turns: 0 }),
    false,
  )
  assert.equal(logic.AGY_SWITCH_BATCH_RESTART_TIMEOUT_MS, 130000, 'batch-restart client timeout must exceed 120s server budget')

  // Trouble detection
  assert.equal(logic.isAgyQuotaLimitTrouble({ kind: 'limit' }), true)
  assert.equal(logic.isAgyQuotaLimitTrouble({ kind: 'api', status: 429 }), true)
  assert.equal(logic.isAgyQuotaLimitTrouble({ kind: 'api', text: 'RESOURCE_EXHAUSTED: quota exceeded' }), true)
  assert.equal(logic.isAgyQuotaLimitTrouble({ kind: 'api', status: 500, text: 'internal server error' }), false)
  assert.equal(logic.isAgyQuotaLimitTrouble({ kind: 'cut' }), false)

  assert.equal(logic.isAgyQuotaLimitApiError({ status: '429', headline: 'Too Many Requests' }), true)
  assert.equal(logic.isAgyQuotaLimitApiError({ status: '503', raw: 'RESOURCE_EXHAUSTED' }), true)
  assert.equal(logic.isAgyQuotaLimitApiError({ status: '500', headline: 'Server error', raw: 'boom' }), false)

  assert.equal(logic.isAgySwitchPollingPhase('starting'), true)
  assert.equal(logic.isAgySwitchPollingPhase('verifying'), true)
  assert.equal(logic.isAgySwitchPollingPhase('awaiting_code'), false)
  assert.equal(logic.isAgySwitchPollingPhase('completed'), false)
}

// ============================================================================
// 2. AgyAccountSwitchBody SSR tests: Stage 1 (preview), Stage 2 (OAuth + plan),
//    and Stage 3 (completed + batch restart + results)
// ============================================================================
{
  const lucideStubUrl = toDataUrl(`
    const React = globalThis.__TEST_REACT__;
    const Icon = (p) => React.createElement('svg', { 'data-icon': p.name || 'ic' });
    export const AlertTriangle = Icon;
    export const ArrowLeftRight = Icon;
    export const Check = Icon;
    export const CheckCircle2 = Icon;
    export const ClipboardPaste = Icon;
    export const Copy = Icon;
    export const ExternalLink = Icon;
    export const Loader2 = Icon;
    export const RotateCw = Icon;
    export const ShieldAlert = Icon;
  `)
  const apiStubUrl = toDataUrl(`
    export class ApiError extends Error {}
    export const api = async () => ({});
    export const errorText = (e) => String(e);
  `)
  const uiStubUrl = toDataUrl(`
    const React = globalThis.__TEST_REACT__;
    export const copyText = async () => true;
    export const Dialog = ({ children }) => React.createElement('div', { className: 'dialog' }, children);
    export const isCoarse = () => false;
    export const keysInUse = () => false;
    export const LoadError = ({ text }) => React.createElement('div', { className: 'load-error' }, text);
    export const useToast = () => () => {};
  `)
  const modalStubUrl = toDataUrl(`
    export const emitAgyAccountSwitchCompleted = () => {};
  `)

  let dlgSrc = readSrc('../src/terminal/AgyAccountSwitchDialog.tsx')
    .replace(/^import type .*\n/gm, '')
    .replace(
      /import \{[^}]+\} from 'react'/,
      'const { useCallback, useEffect, useMemo, useRef, useState } = globalThis.__TEST_REACT__',
    )
    .replace(/'lucide-react'/g, JSON.stringify(lucideStubUrl))
    .replace(/'\.\.\/api'/g, JSON.stringify(apiStubUrl))
    .replace(/'\.\.\/components\/ui'/g, JSON.stringify(uiStubUrl))
    .replace(/'\.\.\/i18n'/g, JSON.stringify(zhI18nUrl))
    .replace(/'\.\/quotaPlan'/g, JSON.stringify(quotaPlanUrl))
    .replace(/'\.\/agyAccountSwitchLogic'/g, JSON.stringify(logicUrl))
    .replace(/'\.\/agyAccountSwitchModal'/g, JSON.stringify(modalStubUrl))

  const { AgyAccountSwitchBody } = await import(toDataUrl(dlgSrc, true))

  const nowSec = 1_700_500_000
  const baseProps = {
    loadingPreview: false,
    previewError: null,
    preview: {
      host_id: 9,
      host_name: 'dev-gpu-01',
      current_account: 'old@example.com',
      signed_out: false,
      shared_server_running: true,
      shared_server_active_turns: 0,
      sessions: [
        {
          work_session_id: 'ws-1',
          pane: '%1',
          transport: 'herdr',
          agy_sid: 'agy-1',
          title: 'Work A',
          cwd: '/repo/a',
          bound_account: 'old@example.com',
          account_state: 'confirmed',
          idle: true,
          shared_server: true,
        },
        {
          work_session_id: 'ws-2',
          pane: '%2',
          transport: 'acp',
          agy_sid: 'agy-2',
          title: 'Work B',
          cwd: '/repo/b',
          bound_account: 'old@example.com',
          account_state: 'confirmed',
          idle: false,
          turn_active: true,
          active_subagents: 2,
          bg_cmds: 1,
        },
        {
          work_session_id: 'ws-3',
          pane: '%3',
          transport: 'tmux',
          agy_sid: 'agy-legacy',
          title: 'Legacy',
          account_state: 'unknown',
          idle: true,
        },
      ],
      other_accounts: [
        {
          account: 'backup@example.com',
          plan: 'Google AI Ultra',
          active_on_host: false,
          updated_at: nowSec - 600,
          groups: [
            {
              name: 'Gemini Models',
              five_hour: { used: 15, resets_at: nowSec + 3600 },
              weekly: { used: 80, resets_at: nowSec - 60 },
            },
          ],
        },
      ],
    },
    flow: null,
    currentAgySid: 'agy-1',
    nowSec,
    starting: false,
    submitting: false,
    cancelling: false,
    restarting: false,
    code: '',
    selectedPlanIndex: null,
    submitError: null,
    copiedUrl: false,
    selectedKeys: new Set(['ws-1\0%1\0agy-1']),
    restartSharedServer: true,
    batchResults: null,
    batchError: null,
    onRetryPreview: () => {},
    onStartFlow: () => {},
    onCodeChange: () => {},
    onSelectPlan: () => {},
    onOpenAuthUrl: () => {},
    onCopyAuthUrl: () => {},
    onPasteCode: () => {},
    onSubmitCode: () => {},
    onSubmitPlan: () => {},
    onCancelFlow: () => {},
    onToggleSession: () => {},
    onToggleSharedServer: () => {},
    onBatchRestart: () => {},
    onRestartFlow: () => {},
    onClose: () => {},
  }

  // Stage 1 — Preview
  const htmlStage1 = renderToStaticMarkup(React.createElement(AgyAccountSwitchBody, baseProps))
  assert.match(htmlStage1, /old@example\.com/)
  assert.match(htmlStage1, /其他已记录账户额度参考/)
  assert.match(htmlStage1, /backup@example\.com/)
  assert.match(htmlStage1, /Google AI Ultra/)
  assert.match(htmlStage1, /已到重置时间/)
  assert.match(htmlStage1, /当前主机有 3 个打开的 Antigravity 会话/)
  assert.match(htmlStage1, /agy logout 与 agy login --no-browser/)
  assert.match(htmlStage1, /获取 Google 登录链接/)

  // Stage 1 (signed out)
  const htmlSignedOutPreview = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      preview: { ...baseProps.preview, signed_out: true, current_account: '' },
    }),
  )
  assert.match(htmlSignedOutPreview, /当前未登录/)

  // Stage 2 — awaiting_code
  const htmlStage2 = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      flow: {
        flow_id: 'flow-123',
        phase: 'awaiting_code',
        auth_url: 'https://accounts.google.com/o/oauth2/v2/auth?client_id=test',
      },
    }),
  )
  assert.match(htmlStage2, /打开 Google 登录页/)
  assert.match(htmlStage2, /复制链接/)
  assert.match(htmlStage2, /粘贴授权码或完整回调链接/)
  assert.match(htmlStage2, /data-touch-nofocus/)
  assert.match(htmlStage2, /完成登录/)
  assert.match(htmlStage2, /取消登录/)

  // Stage 2 — awaiting_plan
  const htmlPlan = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      selectedPlanIndex: 1,
      flow: {
        flow_id: 'flow-123',
        phase: 'awaiting_plan',
        plans: [
          { index: 0, label: 'Google AI Pro' },
          { index: 1, label: 'Google AI Ultra' },
        ],
      },
    }),
  )
  assert.match(htmlPlan, /Google AI Pro/)
  assert.match(htmlPlan, /Google AI Ultra/)
  assert.match(htmlPlan, /确认套餐/)

  // Stage 3 — completed with idle, busy, and unknown sessions
  const htmlStage3 = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      flow: {
        flow_id: 'flow-123',
        phase: 'completed',
        previous_account: 'old@example.com',
        new_account: 'backup@example.com',
        quota: {
          plan: 'Google AI Ultra',
          groups: [
            {
              name: 'Gemini Models',
              five_hour: { used: 10, resets_at: nowSec + 7200 },
              weekly: { used: 20, resets_at: nowSec + 86400 },
            },
          ],
        },
        sessions: baseProps.preview.sessions,
      },
    }),
  )
  assert.match(htmlStage3, /已切换至 backup@example\.com/)
  assert.match(htmlStage3, /Google AI Ultra/)
  assert.match(htmlStage3, /当前会话/)
  assert.match(htmlStage3, /同步重启后台共享 agy server/)
  assert.match(htmlStage3, /一键重启所选会话（1）/)
  assert.match(htmlStage3, /正在运行轮次/)
  assert.match(htmlStage3, /2 个子智能体运行中/)
  assert.match(htmlStage3, /1 个后台命令/)
  assert.match(htmlStage3, /为防止中断任务已自动跳过/)
  assert.match(htmlStage3, /另有 1 个会话启动早于账户记录/)

  // Stage 3 — after batch-restart results
  const batchMap = new Map([
    [
      'ws-1\0%1\0agy-1',
      {
        work_session_id: 'ws-1',
        pane: '%1',
        agy_sid: 'agy-1',
        ok: false,
        skipped_busy: true,
      },
    ],
  ])
  const htmlStage3Done = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      batchResults: batchMap,
      flow: {
        flow_id: 'flow-123',
        phase: 'completed',
        new_account: 'backup@example.com',
        sessions: baseProps.preview.sessions,
      },
    }),
  )
  assert.match(htmlStage3Done, /已转为忙碌，已跳过/)
  assert.match(htmlStage3Done, />完成</)

  // Stage 3 — batch-restart specific error codes (shared_server_restart_failed, host_account_changed, batch_timeout)
  const batchErrMap = new Map([
    [
      'ws-1\0%1\0agy-1',
      {
        work_session_id: 'ws-1',
        pane: '%1',
        agy_sid: 'agy-1',
        ok: false,
        error_code: 'shared_server_restart_failed',
      },
    ],
  ])
  const htmlStage3SharedErr = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      batchResults: batchErrMap,
      flow: {
        flow_id: 'flow-123',
        phase: 'completed',
        new_account: 'backup@example.com',
        sessions: baseProps.preview.sessions,
      },
    }),
  )
  assert.match(htmlStage3SharedErr, /共享 agy server 重启失败/)

  const htmlStage3HostChangedErr = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      batchResults: new Map([
        ['ws-1\0%1\0agy-1', { work_session_id: 'ws-1', pane: '%1', agy_sid: 'agy-1', ok: false, error_code: 'host_account_changed' }],
      ]),
      flow: {
        flow_id: 'flow-123',
        phase: 'completed',
        new_account: 'backup@example.com',
        sessions: baseProps.preview.sessions,
      },
    }),
  )
  assert.match(htmlStage3HostChangedErr, /主机账户已变化，已中止重启/)

  const htmlStage3TimeoutErr = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      batchResults: new Map([
        ['ws-1\0%1\0agy-1', { work_session_id: 'ws-1', pane: '%1', agy_sid: 'agy-1', ok: false, error_code: 'batch_timeout' }],
      ]),
      flow: {
        flow_id: 'flow-123',
        phase: 'completed',
        new_account: 'backup@example.com',
        sessions: baseProps.preview.sessions,
      },
    }),
  )
  assert.match(htmlStage3TimeoutErr, /批量重启超时，已跳过剩余会话/)

  // P2-5: completed phase with empty `sessions: []` or `sessions: undefined` MUST NOT fall back to `preview.sessions`
  const htmlStage3EmptyList = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      flow: {
        flow_id: 'flow-123',
        phase: 'completed',
        new_account: 'backup@example.com',
        sessions: [],
      },
    }),
  )
  assert.match(htmlStage3EmptyList, /当前没有需要重启的旧账户会话/)
  assert.doesNotMatch(htmlStage3EmptyList, /Work A|Work B|一键重启所选会话/, 'completed phase with sessions: [] must not fall back to preview.sessions')

  const htmlStage3UndefList = renderToStaticMarkup(
    React.createElement(AgyAccountSwitchBody, {
      ...baseProps,
      flow: {
        flow_id: 'flow-123',
        phase: 'completed',
        new_account: 'backup@example.com',
      },
    }),
  )
  assert.match(htmlStage3UndefList, /当前没有需要重启的旧账户会话/)
  assert.doesNotMatch(htmlStage3UndefList, /Work A|Work B|一键重启所选会话/, 'completed phase with sessions: undefined must not fall back to preview.sessions')
}

// ============================================================================
// 3. Entry points: QuotaChipPopover, Subscriptions, Conversation, App wiring
// ============================================================================
{
  const lucideStubUrl = toDataUrl(`
    const React = globalThis.__TEST_REACT__;
    const Icon = (p) => React.createElement('svg', { 'data-icon': p.name || 'ic' });
    export const AlertTriangle = Icon;
    export const ArrowLeftRight = Icon;
    export const ArrowUpRight = Icon;
    export const RotateCw = Icon;
  `)
  const settingsStubUrl = toDataUrl(`export const openSettingsModal = () => {};`)
  const agySwitchStubUrl = toDataUrl(`export const openAgyAccountSwitchModal = () => {};`)
  const agentIconsStubUrl = toDataUrl(`
    const React = globalThis.__TEST_REACT__;
    export const AgentIcon = () => React.createElement('span', { className: 'stub-agent-icon' });
    export const ModelGlyph = () => React.createElement('span', { className: 'stub-model-glyph' });
  `)
  const convoTimeStubUrl = toDataUrl(`export const hhmm = () => '12:00';`)

  let popSrc = readSrc('../src/terminal/quotaPopover.tsx')
    .replace(/^import type .*\n/gm, '')
    .replace(/'lucide-react'/g, JSON.stringify(lucideStubUrl))
    .replace(/'\.\.\/i18n'/g, JSON.stringify(zhI18nUrl))
    .replace(/'\.\.\/pages\/settingsModal'/g, JSON.stringify(settingsStubUrl))
    .replace(/'\.\/agyAccountSwitchModal'/g, JSON.stringify(agySwitchStubUrl))
    .replace(/'\.\/agentIcons'/g, JSON.stringify(agentIconsStubUrl))
    .replace(/'\.\/convoTime'/g, JSON.stringify(convoTimeStubUrl))
    .replace(/'\.\/quotaPlan'/g, JSON.stringify(quotaPlanUrl))
    .replace(/'\.\/subscriptions'/g, JSON.stringify(subsUrl))

  const { QuotaChipPopover } = await import(toDataUrl(popSrc, true))

  const htmlAgyPop = renderToStaticMarkup(
    React.createElement(QuotaChipPopover, {
      popRef: { current: null },
      popPos: { left: 10, bottom: 40 },
      agentProgram: 'antigravity',
      agentName: 'Antigravity',
      activeProvider: 'agy',
      hostId: 7,
      currentAgySid: 'agy-1',
      codex: false,
      shown: { known: true, updated_at: 1_700_000_000, account: 'old@example.com' },
      rawQuota: { known: true, updated_at: 1_700_000_000, account: 'old@example.com' },
      globalSubs: null,
      failed: false,
      at: 1_700_000_000,
      now: 1_700_000_100,
      lang: 'zh-CN',
      quotaMode: 'remaining',
      setQuotaMode: () => {},
      refreshing: false,
      refreshNow: () => {},
      onClose: () => {},
    }),
  )
  assert.match(htmlAgyPop, /wb-quota-pop-switch/, 'AGY QuotaChipPopover must render Change host account button in footer')
  assert.match(htmlAgyPop, /更换主机账户…/)
  assert.match(htmlAgyPop, /title="在此主机通过官方登录流程改登其他 Google 账户"/)

  const htmlClaudePop = renderToStaticMarkup(
    React.createElement(QuotaChipPopover, {
      popRef: { current: null },
      popPos: { left: 10, bottom: 40 },
      agentProgram: 'claude',
      agentName: 'Claude',
      activeProvider: 'claude',
      hostId: 7,
      codex: false,
      shown: { known: true, updated_at: 1_700_000_000 },
      rawQuota: { known: true, updated_at: 1_700_000_000 },
      globalSubs: null,
      failed: false,
      at: 1_700_000_000,
      now: 1_700_000_100,
      lang: 'zh-CN',
      quotaMode: 'remaining',
      setQuotaMode: () => {},
      refreshing: false,
      refreshNow: () => {},
      onClose: () => {},
    }),
  )
  assert.doesNotMatch(htmlClaudePop, /wb-quota-pop-switch/, 'Non-AGY QuotaChipPopover must NOT render AGY Switch account button')

  // Source wiring checks for Conversation, Subscriptions, App, and CSS touch rules
  const appSrc = readSrc('../src/app.tsx')
  const subsSrc = readSrc('../src/pages/Subscriptions.tsx')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const dlgRaw = readSrc('../src/terminal/AgyAccountSwitchDialog.tsx')
  const appCss = readSrc('../src/styles/app.css')

  assert.match(appSrc, /lazyRetry\(\(\) =>\s*import\('\.\/terminal\/AgyAccountSwitchDialog'\)/, 'AgyAccountSwitchDialog must be lazy-loaded via lazyRetry')
  assert.match(appSrc, /<AgyAccountSwitchHost \/>/, 'app.tsx must mount global AgyAccountSwitchHost')
  assert.match(subsSrc, /subs-switch-btn/, 'Subscriptions.tsx must render switch button on AGY cards')
  assert.match(subsSrc, /openAgyAccountSwitchModal\(/, 'Subscriptions.tsx must open AgyAccountSwitchDialog')
  assert.match(subsSrc, /AGY_ACCOUNT_SWITCH_COMPLETED/, 'Subscriptions.tsx must reload on account switch completion')
  assert.match(convoSrc, /AgySwitchCtx/, 'Conversation.tsx must provide AgySwitchCtx for AGY conversations')
  assert.match(convoSrc, /isAgyQuotaLimitTrouble\(tr\)/, 'Conversation.tsx TroubleNote must show switch CTA on AGY limit/429 trouble')
  assert.match(convoSrc, /ev\.kind === 'limit' && agySwitch/, 'Conversation.tsx EventNote must show switch CTA on AGY limit event')
  assert.match(convoSrc, /convo-trouble-switch-btn/, 'Conversation.tsx must render compact switch CTA button')
  assert.match(dlgRaw, /keysInUse\(\) \|\| !isCoarse\(\)/, 'AgyAccountSwitchDialog must guard input auto-focus on coarse touch devices')
  assert.match(dlgRaw, /expected_host_account:\s*flow\.new_account/, 'batch-restart must send expected_host_account')
  assert.doesNotMatch(dlgRaw, /sessions \?\? preview\?\.sessions/, 'completed phase must never fall back to preview.sessions')
  assert.match(appCss, /@media \(pointer: coarse\), \(any-pointer: coarse\)[\s\S]*\.agy-switch-code-input\s*\{\s*font-size:\s*var\(--fs-input-touch\)/, 'app.css must enforce >= 16px touch font-size on code input')
}

console.log('agy-account-switch: all tests passed')
