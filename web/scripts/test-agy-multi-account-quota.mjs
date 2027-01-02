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

// 1. Load pure quotaPlan.ts and subscriptions.ts modules
const quotaPlanSrc = readSrc('../src/terminal/quotaPlan.ts')
const quotaPlanUrl = toDataUrl(quotaPlanSrc)
const qp = await import(quotaPlanUrl)

const subsSrc = readSrc('../src/terminal/subscriptions.ts')
const subsUrl = toDataUrl(subsSrc)
const subsMod = await import(subsUrl)

// ============================================================================
// 1. mergeQuotaSeen: cross-account, unknown state, and mismatch transitions
// ============================================================================
{
  const T = 1_700_100_000
  const acctB = {
    at: T * 1000,
    q: {
      known: true,
      updated_at: 200,
      account: 'b@example.com',
      account_state: 'confirmed',
      account_mismatch: false,
      groups: [{ name: 'Gemini Models', five_hour: { used: 40, resets_at: T + 3600 } }],
    },
    last: {
      known: true,
      updated_at: 200,
      account: 'b@example.com',
      account_state: 'confirmed',
      account_mismatch: false,
    },
    lastAt: 200 * 1000,
    n: 5,
    cachedOnly: false,
  }

  // Switching from newer Account B (updated_at: 200) to Session A's older Account A (updated_at: 100) MUST succeed.
  const acctAIncoming = {
    at: T * 1000 + 1000,
    q: {
      known: true,
      updated_at: 100,
      account: 'a@example.com',
      account_state: 'confirmed',
      account_mismatch: true,
      host_account: 'b@example.com',
      groups: [{ name: 'Gemini Models', five_hour: { used: 75, resets_at: T + 3600 } }],
    },
    lastAt: 100 * 1000,
    cachedOnly: true,
  }
  const mergedA = qp.mergeQuotaSeen(acctB, acctAIncoming, 6, { enforceTimestampMonotonicity: true })
  assert.equal(mergedA.changed, true, 'switching from Account B (200) to Account A (100) must bypass monotonicity')
  assert.equal(mergedA.entry.q.account, 'a@example.com')
  assert.equal(mergedA.entry.q.updated_at, 100)
  assert.equal(mergedA.entry.q.account_mismatch, true)

  // Transitioning from known Account B (cachedOnly: false) to account_state: 'unknown' (known: false, cachedOnly: true) MUST succeed.
  const unknownIncoming = {
    at: T * 1000 + 2000,
    q: {
      known: false,
      account_state: 'unknown',
      host_account: 'b@example.com',
    },
    last: undefined,
    lastAt: undefined,
    cachedOnly: true,
  }
  const mergedUnknown = qp.mergeQuotaSeen(acctB, unknownIncoming, 6, { enforceTimestampMonotonicity: true })
  assert.equal(mergedUnknown.changed, true, 'account_state=unknown must replace previous known account entry')
  assert.equal(mergedUnknown.entry.q.known, false)
  assert.equal(mergedUnknown.entry.q.account_state, 'unknown')
  assert.equal(mergedUnknown.entry.q.host_account, 'b@example.com')

  // Same account with same updated_at transitioning mismatch false -> true via cachedOnly: true MUST succeed.
  const mismatchIncoming = {
    at: T * 1000 + 3000,
    q: {
      known: true,
      updated_at: 200,
      account: 'b@example.com',
      account_state: 'confirmed',
      account_mismatch: true,
      host_account: 'c@example.com',
    },
    lastAt: 200 * 1000,
    cachedOnly: true,
  }
  const mergedMismatch = qp.mergeQuotaSeen(acctB, mismatchIncoming, 6, { enforceTimestampMonotonicity: true })
  assert.equal(mergedMismatch.changed, true, 'mismatch state flip on same account must be accepted even via cachedOnly')
  assert.equal(mergedMismatch.entry.q.account_mismatch, true)
  assert.equal(mergedMismatch.entry.q.host_account, 'c@example.com')

  // Same account with NO state change and strictly older updated_at MUST still be rejected.
  const olderSameAcct = {
    at: T * 1000 + 4000,
    q: {
      known: true,
      updated_at: 150,
      account: 'b@example.com',
      account_state: 'confirmed',
      account_mismatch: false,
    },
    lastAt: 150 * 1000,
    cachedOnly: true,
  }
  const rejectedOlder = qp.mergeQuotaSeen(acctB, olderSameAcct, 6, { enforceTimestampMonotonicity: true })
  assert.equal(rejectedOlder.changed, false, 'older snapshot for the exact same account and state must still be rejected')
  assert.equal(rejectedOlder.entry.q.updated_at, 200)

  // Switching from Account B (known, cachedOnly: false) to an unfetched Account C (known: false, cachedOnly: true)
  // MUST succeed and clear Account B's cached quota windows (`last`).
  const unfetchedAcctC = {
    at: T * 1000 + 5000,
    q: {
      known: false,
      account: 'c@example.com',
      account_state: 'confirmed',
      account_mismatch: false,
    },
    last: undefined,
    lastAt: undefined,
    cachedOnly: true,
  }
  assert.equal(
    qp.shouldPreserveQuotaLast(acctB.last, unfetchedAcctC.q, true),
    false,
    'must not preserve old account cached quota windows when account changes to an unfetched account',
  )
  assert.equal(
    qp.shouldPreserveQuotaLast(acctB.last, { known: false, account: 'B@EXAMPLE.COM', account_state: 'confirmed' }, true),
    true,
    'same account cachedOnly miss may preserve last',
  )
  const mergedUnfetchedC = qp.mergeQuotaSeen(acctB, unfetchedAcctC, 7, { enforceTimestampMonotonicity: true })
  assert.equal(mergedUnfetchedC.changed, true, 'account switch to unfetched account must overwrite previous account entry')
  assert.equal(mergedUnfetchedC.entry.q.account, 'c@example.com')
  assert.equal(mergedUnfetchedC.entry.last, undefined)

  // Unknown-account auto-probe helper (60s per-session cooldown, or 15s for pre_login sessions)
  assert.equal(qp.shouldProbeUnknownAgyBinding({ account_state: 'unknown' }, undefined, 100_000), true)
  assert.equal(qp.shouldProbeUnknownAgyBinding({ account_state: 'unknown' }, 70_000, 100_000), false)
  assert.equal(qp.shouldProbeUnknownAgyBinding({ account_state: 'unknown' }, 30_000, 100_000), true)
  assert.equal(qp.shouldProbeUnknownAgyBinding({ account_state: 'unknown', pre_login: true }, 90_000, 100_000), false)
  assert.equal(qp.shouldProbeUnknownAgyBinding({ account_state: 'unknown', pre_login: true }, 80_000, 100_000), true)
  assert.equal(qp.shouldProbeUnknownAgyBinding({ account_state: 'confirmed' }, undefined, 100_000), false)

  // Pre-login chip visibility & dismiss key
  assert.equal(qp.shouldRenderAgyChipWithoutWindows({ account_state: 'unknown', pre_login: true }), true)
  assert.equal(
    qp.agyMismatchDismissKey('sess-1', '', 'New@Example.com', false, true),
    'sess-1\0pre_login\0new@example.com',
  )

  // pendingAutoRestart expectedHostAccount guard
  assert.equal(
    qp.shouldProceedPendingAutoRestart({
      expectedHostAccount: 'New@Example.com',
      currentHostAccount: 'new@example.com',
      hostSignedOut: false,
      mismatch: true,
    }),
    true,
  )
  assert.equal(
    qp.shouldProceedPendingAutoRestart({
      expectedHostAccount: 'new@example.com',
      currentHostAccount: 'third@example.com',
      hostSignedOut: false,
      mismatch: true,
    }),
    false,
    'must abort queued auto-restart if host switched to a different third account',
  )
  assert.equal(
    qp.shouldProceedPendingAutoRestart({
      expectedHostAccount: 'new@example.com',
      currentHostAccount: 'new@example.com',
      hostSignedOut: true,
      mismatch: true,
    }),
    false,
    'must abort queued auto-restart if host signed out',
  )
}

// ============================================================================
// 2. Short account prefix, chip visibility, dismiss keys, and busy-guard parser
// ============================================================================
{
  assert.equal(qp.formatShortAccountPrefix('fujigao20@gmail.com'), 'fujigao20')
  assert.equal(qp.formatShortAccountPrefix('very_long_username_12345@example.com'), 'very_long_use…')
  assert.equal(qp.formatShortAccountPrefix('host:42'), '')
  assert.equal(qp.formatShortAccountPrefix('   '), '')

  // Single account with no mismatch -> keep minimal chip (no account prefix).
  assert.equal(
    qp.shouldShowAgyChipAccountPrefix({ account: 'fujigao20@gmail.com', account_count: 1, account_mismatch: false }),
    false,
  )
  // Multiple accounts -> show short prefix.
  assert.equal(
    qp.shouldShowAgyChipAccountPrefix({ account: 'fujigao20@gmail.com', account_count: 2, account_mismatch: false }),
    true,
  )
  // Mismatch even with account_count omitted/1 -> show short prefix.
  assert.equal(
    qp.shouldShowAgyChipAccountPrefix({ account: 'fujigao20@gmail.com', account_count: 1, account_mismatch: true }),
    true,
  )

  assert.equal(qp.shouldRenderAgyChipWithoutWindows({ account_mismatch: true }), true)
  assert.equal(qp.shouldRenderAgyChipWithoutWindows({ account_state: 'unknown', host_account: 'a@b.com' }), true)
  assert.equal(qp.shouldRenderAgyChipWithoutWindows({ account_state: 'unknown', host_signed_out: true }), true)
  assert.equal(qp.shouldRenderAgyChipWithoutWindows({ account_state: 'unknown' }), false)
  assert.equal(qp.shouldRenderAgyChipWithoutWindows({ account_state: 'confirmed' }), false)

  assert.equal(
    qp.agyMismatchDismissKey('sess-1', 'Alice@Example.com', 'Bob@Example.com', false),
    'sess-1\0alice@example.com\0bob@example.com',
  )
  assert.equal(
    qp.agyMismatchDismissKey('sess-1', 'Alice@Example.com', 'Bob@Example.com', true),
    'sess-1\0alice@example.com\0signed_out',
  )

  assert.deepEqual(
    qp.parseRestartBusyConfirmExtra({
      turn_active: true,
      active_subagents: 2,
      bg_cmds: 1,
      shared_server: true,
      shared_server_active_turns: 3,
    }),
    {
      turn_active: true,
      active_subagents: 2,
      bg_cmds: 1,
      shared_server: true,
      shared_server_active_turns: 3,
    },
  )
  assert.deepEqual(qp.parseRestartBusyConfirmExtra(null), {})
}

// ============================================================================
// 3. QuotaChipPopover & resolveQuotaAccountLabel SSR behavioral checks
// ============================================================================
{
  const i18nRaw = readSrc('../src/i18n.ts')
  const zh = new Map()
  const en = new Map()
  let mode = null
  for (const l of i18nRaw.split('\n')) {
    if (/^const zh\s*=/.test(l)) mode = 'zh'
    else if (/^const en\s*[:=]/.test(l)) mode = 'en'
    else if (/^\}\s*$/.test(l)) mode = null
    const m = /^\s*'([^']+)':\s*(['"])(.*)\2,?\s*$/.exec(l)
    if (m && mode) (mode === 'zh' ? zh : en).set(m[1], m[3].replace(/\\'/g, "'").replace(/\\"/g, '"'))
  }
  const makeI18nStubUrl = (langName, table) =>
    toDataUrl(`
      const table = ${JSON.stringify(Object.fromEntries(table))};
      export const getLang = () => ${JSON.stringify(langName)};
      export const relTime = () => 'just now';
      export const t = (k, p) => {
        let s = table[k] ?? k;
        if (p) for (const [kk, vv] of Object.entries(p)) s = s.replaceAll('{' + kk + '}', String(vv));
        return s;
      };
    `)
  const zhI18nUrl = makeI18nStubUrl('zh-CN', zh)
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

  const popMod = await import(toDataUrl(popSrc, true))

  const globalSubs = [
    {
      provider: 'agy',
      account_key: 'acct:other@example.com',
      account_label: 'other@example.com',
      host_id: 7,
      host_name: 'devbox',
      hosts: [{ host_id: 7, host_name: 'devbox', seen_at: 1000 }],
      quota: { known: true },
      updated_at: 1000,
      seen_at: 1000,
      can_refresh: true,
    },
  ]

  // resolveQuotaAccountLabel MUST NOT fall back to globalSubs for agy account_state='unknown'.
  assert.equal(
    popMod.resolveQuotaAccountLabel(undefined, 'agy', 7, globalSubs, 'unknown'),
    '',
    'agy unknown account_state must never fall back to globalSubs',
  )
  assert.equal(
    popMod.resolveQuotaAccountLabel('other@example.com', 'agy', 7, globalSubs, 'unknown'),
    '',
    'agy unknown account_state must suppress account label completely',
  )
  assert.equal(
    popMod.resolveQuotaAccountLabel('alice@example.com', 'agy', 7, globalSubs, 'confirmed'),
    'alice@example.com',
  )

  const now = 1_700_200_000
  // 3a. Unknown pre-tracking session with host_account shows note, Restart CTA ONLY (no Bind-to-host button), "主机已记录账户" header, and no leaked globalSubs label.
  const htmlUnknown = renderToStaticMarkup(
    React.createElement(popMod.QuotaChipPopover, {
      popRef: { current: null },
      popPos: { left: 12, bottom: 40 },
      agentProgram: 'antigravity',
      agentName: 'Antigravity',
      activeProvider: 'agy',
      hostId: 7,
      codex: false,
      shown: undefined,
      rawQuota: {
        known: false,
        account_state: 'unknown',
        host_account: 'active@example.com',
        other_accounts: [
          {
            account: 'active@example.com',
            plan: 'Google AI Ultra',
            active_on_host: true,
            updated_at: now - 30,
            groups: [{ name: 'Gemini Models', five_hour: { used: 10, resets_at: now + 3600 } }],
          },
        ],
      },
      globalSubs,
      failed: false,
      at: undefined,
      now,
      lang: 'zh-CN',
      quotaMode: 'remaining',
      setQuotaMode: () => {},
      refreshing: false,
      refreshNow: () => {},
      onRestartSession: () => {},
      onClose: () => {},
    }),
  )
  assert.doesNotMatch(htmlUnknown, /other@example\.com/, 'must not leak unrelated globalSubs account')
  assert.match(htmlUnknown, /此会话启动早于账户记录（主机当前登录 active@example\.com）。重启会话即可生效该账户，或在终端运行 \/usage 识别当前账户。/)
  assert.doesNotMatch(htmlUnknown, /绑定为 active@example\.com|wb-quota-pop-bind-act/, 'must NOT render misleading Bind-to-host button')
  assert.match(htmlUnknown, /重启会话/)
  assert.match(htmlUnknown, /主机已记录账户/)
  assert.doesNotMatch(htmlUnknown, /其他已记录账户/, 'unknown session popover must say 主机已记录账户, not 其他已记录账户')
  assert.equal(zh.get('quota.agyUnknownChip'), '账户待确认')
  assert.equal(en.get('quota.agyUnknownChip'), 'Verify account')
  assert.equal(zh.get('quota.agyPreLoginChip'), '登录前旧会话')
  assert.equal(en.get('quota.agyPreLoginChip'), 'Pre-login session')
  assert.equal(zh.get('convo.agyAcct.restartSwitch'), '重启会话')
  assert.equal(en.get('convo.agyAcct.restartSwitch'), 'Restart session')
  assert.equal(zh.get('quota.restartToSwitch'), '重启会话')
  assert.equal(en.get('quota.restartToSwitch'), 'Restart session')
  assert.equal(zh.get('agySwitch.switchAction'), '更换主机账户…')
  assert.equal(en.get('agySwitch.switchAction'), 'Change host account…')
  assert.equal(zh.get('agySwitch.title'), '更换主机 Antigravity 账户')
  assert.equal(en.get('agySwitch.title'), 'Change host Antigravity account')

  // 3a-prelogin. Pre-login session (account_state='unknown' && pre_login=true) shows /usage guidance with Restart CTA only (no Bind-to-host).
  const htmlPreLogin = renderToStaticMarkup(
    React.createElement(popMod.QuotaChipPopover, {
      popRef: { current: null },
      popPos: { left: 12, bottom: 40 },
      agentProgram: 'antigravity',
      agentName: 'Antigravity',
      activeProvider: 'agy',
      hostId: 7,
      codex: false,
      shown: undefined,
      rawQuota: {
        known: false,
        account_state: 'unknown',
        pre_login: true,
        host_account: 'active@example.com',
      },
      globalSubs,
      failed: false,
      at: undefined,
      now,
      lang: 'zh-CN',
      quotaMode: 'remaining',
      setQuotaMode: () => {},
      refreshing: false,
      refreshNow: () => {},
      onRestartSession: () => {},
      onClose: () => {},
    }),
  )
  assert.match(htmlPreLogin, /此会话启动于主机登录 active@example\.com 之前（重启会话即可生效 active@example\.com，或在终端运行 \/usage 读取旧账户额度）。/)
  assert.doesNotMatch(htmlPreLogin, /绑定为 active@example\.com|wb-quota-pop-bind-act/, 'pre-login popover must NOT render Bind-to-host button')
  assert.match(htmlPreLogin, /重启会话/)

  // 3b. Account mismatch with other_accounts renders mismatch callout, restart CTA, active badge, and honest past-reset copy.
  const htmlMismatch = renderToStaticMarkup(
    React.createElement(popMod.QuotaChipPopover, {
      popRef: { current: null },
      popPos: { left: 12, bottom: 40 },
      agentProgram: 'antigravity',
      agentName: 'Antigravity',
      activeProvider: 'agy',
      hostId: 7,
      codex: false,
      shown: {
        known: true,
        updated_at: now - 120,
        plan: 'Google AI Ultra',
        account: 'old@example.com',
        groups: [{ name: 'Gemini Models', five_hour: { used: 30, resets_at: now + 3600 } }],
      },
      rawQuota: {
        known: true,
        updated_at: now - 120,
        plan: 'Google AI Ultra',
        account: 'old@example.com',
        account_state: 'confirmed',
        account_mismatch: true,
        host_account: 'new@example.com',
        account_count: 2,
        groups: [{ name: 'Gemini Models', five_hour: { used: 30, resets_at: now + 3600 } }],
        other_accounts: [
          {
            account: 'new@example.com',
            plan: 'Google AI Pro',
            active_on_host: true,
            updated_at: now - 60,
            groups: [{ name: 'Gemini Models', five_hour: { used: 15, resets_at: now + 3600 } }],
          },
          {
            account: 'stale@example.com',
            plan: 'Google AI Pro',
            active_on_host: false,
            updated_at: now - 7200,
            groups: [{ name: 'Gemini Models', five_hour: { used: 80, resets_at: now - 600 } }],
          },
        ],
      },
      globalSubs,
      failed: false,
      at: now - 120,
      now,
      lang: 'zh-CN',
      quotaMode: 'remaining',
      setQuotaMode: () => {},
      refreshing: false,
      refreshNow: () => {},
      onRestartSession: () => {},
      onClose: () => {},
    }),
  )
  assert.match(htmlMismatch, /此会话仍绑定 old@example\.com · 主机已切换至 new@example\.com/)
  assert.match(htmlMismatch, /class="wb-quota-pop-mismatch-act">重启会话<\/button>/)
  assert.match(htmlMismatch, /其他已记录账户/)
  assert.match(htmlMismatch, /new@example\.com/)
  assert.match(htmlMismatch, /主机当前登录/)
  assert.match(htmlMismatch, /stale@example\.com/)
  assert.match(htmlMismatch, /未在主机登录/)
  assert.match(htmlMismatch, /已到重置时间/)
  assert.match(htmlMismatch, /更换主机账户…/)

  // 3c. Host signed out mismatch MUST NOT render Restart session button.
  const htmlSignedOut = renderToStaticMarkup(
    React.createElement(popMod.QuotaChipPopover, {
      popRef: { current: null },
      popPos: { left: 12, bottom: 40 },
      agentProgram: 'antigravity',
      agentName: 'Antigravity',
      activeProvider: 'agy',
      hostId: 7,
      codex: false,
      shown: {
        known: true,
        updated_at: now - 120,
        account: 'old@example.com',
      },
      rawQuota: {
        known: true,
        updated_at: now - 120,
        account: 'old@example.com',
        account_state: 'confirmed',
        account_mismatch: true,
        host_signed_out: true,
      },
      globalSubs,
      failed: false,
      at: now - 120,
      now,
      lang: 'zh-CN',
      quotaMode: 'remaining',
      setQuotaMode: () => {},
      refreshing: false,
      refreshNow: () => {},
      onRestartSession: () => {},
      onClose: () => {},
    }),
  )
  assert.match(htmlSignedOut, /主机已退出登录/)
  assert.doesNotMatch(htmlSignedOut, /wb-quota-pop-mismatch-act/, 'must not encourage restart while host is signed out')
}

// ============================================================================
// 4. Subscriptions inactive & active_on_host helpers & rendering assertions
// ============================================================================
{
  assert.equal(
    subsMod.isSubscriptionAccountInactive({
      provider: 'agy',
      account_key: 'acct:old@example.com',
      refresh_reason: 'account_inactive',
      active_on_host: false,
    }),
    true,
  )
  assert.equal(
    subsMod.isSubscriptionAccountInactive({
      provider: 'agy',
      account_key: 'acct:old@example.com',
      refresh_reason: '',
      active_on_host: false,
    }),
    true,
  )
  assert.equal(
    subsMod.isSubscriptionAccountInactive({
      provider: 'agy',
      account_key: 'acct:active@example.com',
      refresh_reason: '',
      active_on_host: true,
    }),
    false,
  )
  assert.equal(
    subsMod.isSubscriptionAccountInactive({
      provider: 'claude',
      account_key: 'acct:foo',
      refresh_reason: 'host_offline',
    }),
    false,
  )
  assert.equal(subsMod.subscriptionRefreshErrorKey('account_inactive'), 'subs.accountInactive')

  const subsPageSrc = readSrc('../src/pages/Subscriptions.tsx')
  assert.match(subsPageSrc, /is-active-host/, 'Subscriptions.tsx must render active-on-host badge for multi-account AGY')
  assert.match(subsPageSrc, /is-inactive/, 'Subscriptions.tsx must render neutral inactive badge for signed-out AGY')
  assert.match(subsPageSrc, /subs\.windowInactiveExpiredNote/, 'Subscriptions.tsx must render honest past-reset note for inactive expired windows')
}

// ============================================================================
// 5. Conversation.tsx & terminal.css multi-account mismatch banner & busy guard
// ============================================================================
{
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const popRawSrc = readSrc('../src/terminal/quotaPopover.tsx')
  const termCss = readSrc('../src/styles/terminal.css')
  const appCss = readSrc('../src/styles/app.css')

  assert.match(convoSrc, /convo-agy-acct-banner/, 'Conversation.tsx must render AGY account mismatch banner')
  assert.doesNotMatch(convoSrc, /convo\.agyAcct\.ackInTerminal|handleAgyAccountAck|conversation\/agy-account-ack/, 'Conversation.tsx must NOT render misleading Switched here / ackInTerminal button')
  assert.doesNotMatch(popRawSrc, /quota\.bindToHost|onBindToHost|wb-quota-pop-bind-act/, 'quotaPopover.tsx must NOT render misleading Bind-to-host button')
  assert.match(convoSrc, /shouldProbeUnknownAgyBinding/, 'Conversation.tsx must auto-probe unknown AGY binding per session')
  assert.match(convoSrc, /shouldPreserveQuotaLast/, 'Conversation.tsx askQuota must clear stale last when account changes to unfetched account')
  assert.match(convoSrc, /shouldProceedPendingAutoRestart/, 'Conversation.tsx pendingAutoRestart must verify expectedHostAccount before firing')
  assert.match(convoSrc, /err\.code === 'agent_busy_confirm'/, 'Conversation.tsx must open busy-guard modal on 409 agent_busy_confirm')
  assert.match(convoSrc, /restart_shared_server/, 'Conversation.tsx must support restart_shared_server option')
  assert.match(convoSrc, /pendingAutoRestart/, 'Conversation.tsx must support queued auto-restart when idle')
  assert.match(convoSrc, /wb-quota\.is-mismatch|(?:isAgyMismatch|isAgyWarnChip) \? ' is-mismatch'/, 'QuotaChip must apply .is-mismatch warning class')
  assert.match(convoSrc, /quota\.agyPreLoginChip/, 'QuotaChip must render pre-login chip label when account_state=unknown and pre_login=true')
  assert.match(convoSrc, /convo\.agyAcct\.preLogin/, 'Conversation.tsx must render pre-login warning banner')
  assert.match(convoSrc, /AGY_PRELOGIN_PROBE_COOLDOWN_MS/, 'Conversation.tsx must run 15s passive /usage re-probe for pre-login sessions')
  assert.match(termCss, /html\.kb-open \.agents-chat :is\([^)]*\.convo-agy-acct-banner\)/, 'terminal.css must hide mismatch banner when phone keyboard is open')
  assert.match(appCss, /\.wb-quota\.is-mismatch\s*\{/, 'app.css must style .wb-quota.is-mismatch')
  assert.match(appCss, /\.subs-badge\.is-inactive\s*\{/, 'app.css must style .subs-badge.is-inactive')
  assert.match(appCss, /\.subs-badge\.is-active-host\s*\{/, 'app.css must style .subs-badge.is-active-host')
}

console.log('agy-multi-account-quota: all tests passed')
