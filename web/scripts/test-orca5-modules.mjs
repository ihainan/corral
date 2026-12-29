import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript-api'

function loadTs(relPath, extraImports = {}, jsx = false) {
  let src = readFileSync(fileURLToPath(new URL(relPath, import.meta.url)), 'utf8')
  for (const [spec, url] of Object.entries(extraImports)) {
    src = src.replaceAll(`'${spec}'`, `'${url}'`).replaceAll(`"${spec}"`, `"${url}"`)
  }
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.React } : {}),
    },
  })
  const preamble = jsx ? `const React = globalThis.__TEST_REACT__\n` : ''
  return `data:text/javascript;base64,${Buffer.from(preamble + outputText).toString('base64')}`
}

globalThis.__TEST_REACT__ = React
globalThis.localStorage = { getItem: () => null, setItem: () => {}, removeItem: () => {} }
Object.defineProperty(globalThis, 'navigator', { value: { language: 'zh-CN' }, configurable: true, writable: true })
globalThis.document = { documentElement: { lang: 'zh-CN' } }

const reactStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
export const useState = React.useState
export const useEffect = React.useEffect
export default React
`,
).toString('base64')}`

const lucideStubUrl = `data:text/javascript;base64,${Buffer.from(
  `const React = globalThis.__TEST_REACT__
const mk = (name) => function Icon(props) { return React.createElement('svg', { 'data-icon': name, className: props.className }) }
export const AlertCircle = mk('AlertCircle')
export const Bell = mk('Bell')
export const Check = mk('Check')
export const ChevronDown = mk('ChevronDown')
export const ChevronUp = mk('ChevronUp')
export const Clock = mk('Clock')
export const Columns2 = mk('Columns2')
export const Copy = mk('Copy')
export const Loader2 = mk('Loader2')
export const Palette = mk('Palette')
export const RotateCcw = mk('RotateCcw')
export const Search = mk('Search')
export const X = mk('X')
`,
).toString('base64')}`

const i18nUrl = loadTs('../src/i18n.ts')
const i18n = await import(i18nUrl)

// ============================================================================
// 1. Floating Running Subagents Pill (waitingSubagents.ts + WaitingSubagentsBar.tsx)
// ============================================================================
{
  const waitingUrl = loadTs('../src/terminal/waitingSubagents.ts')
  const waitingMod = await import(waitingUrl)
  const askData = JSON.parse(
    readFileSync(fileURLToPath(new URL('../src/terminal/askTextData.json', import.meta.url)), 'utf8'),
  )
  const askTextSrc = readFileSync(
    fileURLToPath(new URL('../src/terminal/askText.ts', import.meta.url)),
    'utf8',
  )
    .replace("import { getLang, t } from '../i18n'", `import { getLang, t } from '${i18nUrl}'`)
    .replace("import askTextData from './askTextData.json'", `const askTextData = ${JSON.stringify(askData)}`)
  const askTextUrl = `data:text/javascript;base64,${Buffer.from(
    ts.transpileModule(askTextSrc, {
      compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
    }).outputText,
  ).toString('base64')}`

  const barUrl = loadTs(
    '../src/terminal/WaitingSubagentsBar.tsx',
    {
      react: reactStubUrl,
      'lucide-react': lucideStubUrl,
      '../i18n': i18nUrl,
      './askText': askTextUrl,
      './waitingSubagents': waitingUrl,
    },
    true,
  )
  const { WaitingSubagentsBar } = await import(barUrl)
  const noop = () => {}

  const candidates = [
    { key: 'h1:w1:p1', title: 'Backend worker', role: 'Backend', detail: 'Running go test', status: 'working', lost: false, lineageSource: 'corral_spawn', onPick: noop },
    { key: 'h1:w1:p2', title: 'CSS worker', status: 'working', lost: false, lineageSource: 'metadata', onPick: noop },
    { key: 'h1:w1:p3', title: 'Unconfirmed worker', status: 'working', lost: false, lineageSource: 'heuristic', onPick: noop },
    { key: 'h1:w1:p4', title: 'Lost worker', status: 'working', lost: true, lineageSource: 'corral_spawn', onPick: noop },
    { key: 'h1:w1:p5', title: 'Blocked worker', status: 'blocked', waitKind: 'approve', lost: false, lineageSource: 'tool_log', onPick: noop },
    { key: 'h1:w1:p6', title: 'Idle worker', status: 'idle', lost: false, lineageSource: 'manual', onPick: noop },
  ]

  const running = waitingMod.selectRunningConfirmedChildren(candidates)
  assert.deepEqual(
    running.map((x) => x.key),
    ['h1:w1:p1', 'h1:w1:p2'],
    'selectRunningConfirmedChildren must enforce confirmed lineage, !lost, and status === working',
  )
  const waiting = waitingMod.selectWaitingConfirmedChildren(candidates)
  assert.deepEqual(waiting.map((x) => x.key), ['h1:w1:p5'])

  // Priority rule: waiting items win over running pill, and show +N running badge.
  i18n.setLang('zh-CN')
  const waitingWinsHtml = renderToStaticMarkup(
    React.createElement(WaitingSubagentsBar, {
      items: waiting,
      runningItems: running,
      canSplit: true,
      onSplit: noop,
    }),
  )
  assert.ok(waitingWinsHtml.includes('convo-subwait-single'), 'waiting bar takes priority when items > 0')
  assert.equal(waitingWinsHtml.includes('is-running-pill'), false, 'must not render running pill while waiting items exist')
  assert.ok(waitingWinsHtml.includes('+ 2 运行中'), 'waiting bar displays + N running badge')

  // Running-only mode renders floating pill and expandable fold list.
  const pillHtml = renderToStaticMarkup(
    React.createElement(WaitingSubagentsBar, {
      items: [],
      runningItems: running,
      canSplit: true,
      onSplitItem: noop,
      open: true,
    }),
  )
  assert.ok(pillHtml.includes('convo-subwait is-running-pill is-open'))
  assert.ok(pillHtml.includes('2 运行中'))
  assert.ok(pillHtml.includes('Backend · Backend worker'))
  assert.ok(pillHtml.includes('Running go test'))
  assert.ok(pillHtml.includes('分屏查看'))

  // Phone (canSplit=false) hides split button inside running pill fold.
  const pillNoSplitHtml = renderToStaticMarkup(
    React.createElement(WaitingSubagentsBar, {
      items: [],
      runningItems: running,
      canSplit: false,
      onSplitItem: noop,
      open: true,
    }),
  )
  assert.equal(pillNoSplitHtml.includes('分屏查看'), false, 'split button hidden when canSplit is false')

  // suppressedByOverlay hides running pill, but never suppresses urgent waiting bar.
  const suppressedHtml = renderToStaticMarkup(
    React.createElement(WaitingSubagentsBar, {
      items: [],
      runningItems: running,
      canSplit: true,
      suppressedByOverlay: true,
    }),
  )
  assert.equal(suppressedHtml, '', 'suppressedByOverlay hides running-only pill')

  const urgentNotSuppressed = renderToStaticMarkup(
    React.createElement(WaitingSubagentsBar, {
      items: waiting,
      runningItems: running,
      canSplit: true,
      suppressedByOverlay: true,
    }),
  )
  assert.ok(urgentNotSuppressed.includes('convo-subwait-single'), 'waiting subagents stay visible even when overlay active')

  // English copy check.
  i18n.setLang('en')
  const pillEnHtml = renderToStaticMarkup(
    React.createElement(WaitingSubagentsBar, {
      items: [],
      runningItems: running,
      canSplit: true,
      onSplitItem: noop,
      open: true,
    }),
  )
  assert.ok(pillEnHtml.includes('2 running'))
  assert.ok(pillEnHtml.includes('Open in split'))
}

// ============================================================================
// 2. Worker Split Auto-Close State Machine & Banner (P0-2)
// ============================================================================
{
  const acUrl = loadTs('../src/terminal/workerSplitAutoClose.ts')
  const ac = await import(acUrl)
  const bannerUrl = loadTs(
    '../src/terminal/WorkerAutoCloseBanner.tsx',
    {
      react: reactStubUrl,
      'lucide-react': lucideStubUrl,
      '../i18n': i18nUrl,
      './workerSplitAutoClose': acUrl,
    },
    true,
  )
  const { WorkerAutoCloseBanner } = await import(bannerUrl)

  const id = { tabId: 'tab-child', groupId: 'g2', childKey: 'h1:w1:child', parentKey: 'h1:w1:parent' }
  const matchingSnapshot = {
    visibleGroups: [
      { id: 'g1', frontTabId: 'tab-parent', tabs: [{ id: 'tab-parent', key: 'h1:w1:parent' }] },
      { id: 'g2', frontTabId: 'tab-child', tabs: [{ id: 'tab-child', key: 'h1:w1:child' }] },
    ],
  }

  // Manually splitting an already-idle historical tab NEVER auto-closes.
  let st = ac.createWorkerSplitAutoCloseState()
  st = ac.registerWorkerSplit(st, { identity: id, autoCloseEligible: true, status: 'idle', nowMs: 1000 })
  let entry = ac.getWorkerSplitEntry(st, id.tabId, id.childKey)
  assert.equal(entry.observedActive, false)
  assert.equal(entry.deadlineMs, null)
  st = ac.syncWorkerSplitStatus(st, { identity: id, status: 'done', nowMs: 2000 })
  entry = ac.getWorkerSplitEntry(st, id.tabId, id.childKey)
  assert.equal(entry.deadlineMs, null, 'never observed live active state -> must not arm')
  assert.equal(ac.shouldCommitWorkerSplitClose(entry, matchingSnapshot, 999_999), false)

  // Non-eligible split NEVER auto-closes even on working -> done.
  let nonElig = ac.registerWorkerSplit(ac.createWorkerSplitAutoCloseState(), {
    identity: id,
    autoCloseEligible: false,
    status: 'working',
    nowMs: 1000,
  })
  nonElig = ac.syncWorkerSplitStatus(nonElig, { identity: id, status: 'done', nowMs: 2000 })
  assert.equal(ac.getWorkerSplitEntry(nonElig, id.tabId, id.childKey).deadlineMs, null)

  // Eligible split observing live working -> done arms 120_000ms grace.
  let live = ac.registerWorkerSplit(ac.createWorkerSplitAutoCloseState(), {
    identity: id,
    autoCloseEligible: true,
    status: 'working',
    nowMs: 10_000,
  })
  assert.deepEqual(ac.getWorkerSplitBannerView(ac.getWorkerSplitEntry(live, id.tabId, id.childKey), 10_000), {
    mode: 'running',
    remainingMs: null,
    countdownText: null,
  })

  live = ac.syncWorkerSplitStatus(live, { identity: id, status: 'done', nowMs: 20_000 })
  entry = ac.getWorkerSplitEntry(live, id.tabId, id.childKey)
  assert.equal(entry.deadlineMs, 140_000)
  assert.deepEqual(ac.getWorkerSplitBannerView(entry, 38_000), {
    mode: 'countdown',
    remainingMs: 102_000,
    countdownText: '1:42',
  })

  // Repeated settled sync does NOT reset existing countdown.
  live = ac.syncWorkerSplitStatus(live, { identity: id, status: 'idle', nowMs: 50_000 })
  assert.equal(ac.getWorkerSplitEntry(live, id.tabId, id.childKey).deadlineMs, 140_000)

  // Input blocker immediately suspends countdown.
  live = ac.syncWorkerSplitStatus(live, { identity: id, status: 'idle', isBlockedOnInput: true, nowMs: 60_000 })
  assert.equal(ac.getWorkerSplitEntry(live, id.tabId, id.childKey).deadlineMs, null)

  // Resuming working -> later settling re-arms a fresh 120_000ms.
  live = ac.syncWorkerSplitStatus(live, { identity: id, status: 'working', nowMs: 70_000 })
  assert.equal(ac.getWorkerSplitEntry(live, id.tabId, id.childKey).deadlineMs, null)
  live = ac.syncWorkerSplitStatus(live, { identity: id, status: 'done', nowMs: 80_000 })
  entry = ac.getWorkerSplitEntry(live, id.tabId, id.childKey)
  assert.equal(entry.deadlineMs, 200_000)

  // Expiry commit guard checks EVERY workspace precondition.
  assert.equal(ac.shouldCommitWorkerSplitClose(entry, matchingSnapshot, 199_999), false, 'not expired yet')
  assert.equal(ac.shouldCommitWorkerSplitClose(entry, matchingSnapshot, 200_000), true, 'exact match at expiry commits')
  assert.equal(
    ac.shouldCommitWorkerSplitClose(entry, { ...matchingSnapshot, isBlockedOnInput: true }, 200_000),
    false,
    'blocked on input prevents close',
  )
  assert.equal(
    ac.shouldCommitWorkerSplitClose(entry, { visibleGroups: [matchingSnapshot.visibleGroups[1]] }, 200_000),
    false,
    'single-group workspace prevents close',
  )
  assert.equal(
    ac.shouldCommitWorkerSplitClose(
      entry,
      {
        visibleGroups: [
          { id: 'g1', frontTabId: 'tab-other', tabs: [{ id: 'tab-other', key: 'h1:w1:other' }] },
          matchingSnapshot.visibleGroups[1],
        ],
      },
      200_000,
    ),
    false,
    'primary group switched away from parentKey prevents close',
  )
  assert.equal(
    ac.shouldCommitWorkerSplitClose(
      entry,
      {
        visibleGroups: [
          matchingSnapshot.visibleGroups[0],
          { id: 'g2', frontTabId: 'tab-other', tabs: [{ id: 'tab-child', key: 'h1:w1:child' }, { id: 'tab-other', key: 'h1:w1:x' }] },
        ],
      },
      200_000,
    ),
    false,
    'secondary group front tab switched away prevents close',
  )

  // Permanent cancel via keepWorkerSplitOpen survives subsequent syncs & re-registrations.
  live = ac.keepWorkerSplitOpen(live, id)
  live = ac.syncWorkerSplitStatus(live, { identity: id, status: 'working', nowMs: 210_000 })
  live = ac.syncWorkerSplitStatus(live, { identity: id, status: 'done', nowMs: 220_000 })
  live = ac.registerWorkerSplit(live, { identity: id, autoCloseEligible: true, status: 'done', armedOnOpenWhileRunning: true, nowMs: 225_000 })
  entry = ac.getWorkerSplitEntry(live, id.tabId, id.childKey)
  assert.equal(entry.keptOpen, true)
  assert.equal(entry.deadlineMs, null)
  assert.equal(ac.getWorkerSplitBannerView(entry, 225_000), null)
  assert.equal(ac.shouldCommitWorkerSplitClose(entry, matchingSnapshot, 999_999), false)

  // armedOnOpenWhileRunning arms even if worker settled between click and mount.
  const armed = ac.registerWorkerSplit(ac.createWorkerSplitAutoCloseState(), {
    identity: id,
    autoCloseEligible: true,
    status: 'done',
    armedOnOpenWhileRunning: true,
    nowMs: 5000,
  })
  assert.equal(ac.getWorkerSplitEntry(armed, id.tabId, id.childKey).deadlineMs, 125_000)

  // Round-3 Fix 1: normalizeWorkerLifecycleStatus & isActiveWorkerStatus/isSettledWorkerStatus are 100% idempotent.
  const reconciledActive = ac.reconcileWorkerLifecycleStatus('idle', 'working', true)
  assert.equal(reconciledActive, 'active')
  assert.equal(ac.normalizeWorkerLifecycleStatus(reconciledActive), 'active')
  assert.equal(ac.isActiveWorkerStatus(reconciledActive), true, 'already-normalized active must stay active')
  assert.equal(ac.isSettledWorkerStatus('settled'), true, 'already-normalized settled must stay settled')
  let idemSt = ac.registerWorkerSplit(ac.createWorkerSplitAutoCloseState(), {
    identity: id,
    autoCloseEligible: true,
    status: reconciledActive,
    armedOnOpenWhileRunning: false,
    nowMs: 50_000,
  })
  assert.equal(ac.getWorkerSplitEntry(idemSt, id.tabId, id.childKey).observedActive, true)
  assert.equal(ac.getWorkerSplitEntry(idemSt, id.tabId, id.childKey).deadlineMs, null)
  idemSt = ac.syncWorkerSplitStatus(idemSt, {
    identity: id,
    status: 'settled',
    nowMs: 60_000,
  })
  assert.equal(
    ac.getWorkerSplitEntry(idemSt, id.tabId, id.childKey).deadlineMs,
    60_000 + 120_000,
    'reconciled active -> settled must arm exact 120s deadline even when armedOnOpenWhileRunning=false',
  )

  // Banner render tests (zh-CN and en).
  i18n.setLang('zh-CN')
  const runHtml = renderToStaticMarkup(
    React.createElement(WorkerAutoCloseBanner, { mode: 'running', onKeepOpen: () => {} }),
  )
  assert.ok(runHtml.includes('worker-autoclose-banner is-running'))
  assert.ok(runHtml.includes('子智能体 · 完成后 2 分钟自动收起分屏'))
  assert.ok(runHtml.includes('保持打开'))
  assert.equal(runHtml.includes('立即收起'), false)

  const cdHtml = renderToStaticMarkup(
    React.createElement(WorkerAutoCloseBanner, {
      mode: 'countdown',
      remainingMs: 102_000,
      onKeepOpen: () => {},
      onCloseNow: () => {},
    }),
  )
  assert.ok(cdHtml.includes('worker-autoclose-banner is-countdown'))
  assert.ok(cdHtml.includes('子智能体已完成 · 1:42 后自动收起分屏'))
  assert.ok(cdHtml.includes('保持打开'))
  assert.ok(cdHtml.includes('立即收起'))

  assert.equal(
    renderToStaticMarkup(React.createElement(WorkerAutoCloseBanner, { mode: 'suspended', onKeepOpen: () => {} })),
    '',
  )

  i18n.setLang('en')
  const cdEnHtml = renderToStaticMarkup(
    React.createElement(WorkerAutoCloseBanner, {
      mode: 'countdown',
      remainingMs: 65_000,
      onKeepOpen: () => {},
      onCloseNow: () => {},
    }),
  )
  assert.ok(cdEnHtml.includes('Closing split in 1:05'))
  assert.ok(cdEnHtml.includes('Keep open'))
  assert.ok(cdEnHtml.includes('Close split now'))
}

// ============================================================================
// 3. Bounded MRU Closed Tab Stack & Pin/Split Restoration (closedTabsStack.ts)
// ============================================================================
{
  const draftPolicyUrl = loadTs('../src/terminal/draftTabPolicy.ts')
  const closedUrl = loadTs('../src/terminal/closedTabsStack.ts', { './draftTabPolicy': draftPolicyUrl })
  const closed = await import(closedUrl)

  const mkEntry = (key, opts = {}) => ({
    tab: { id: `t-${key}`, key, s: opts.s ?? `sess-${key}`, title: `Agent ${key}` },
    groupId: opts.groupId ?? 'g1',
    index: opts.index ?? 0,
    wasPinned: Boolean(opts.wasPinned),
    closedAt: opts.closedAt ?? 1000,
  })

  // Skips draft tabs, deduplicates by tab.key, bounds at MAX_CLOSED_TABS = 20.
  let stack = []
  stack = closed.pushClosedTabs(stack, [
    mkEntry('draft:abc', { closedAt: 1 }),
    mkEntry('k1', { groupId: 'g1', index: 1, closedAt: 2 }),
    mkEntry('k2', { groupId: 'g2', index: 0, wasPinned: false, closedAt: 3 }),
    mkEntry('k1', { groupId: 'g2', index: 2, wasPinned: true, closedAt: 4 }),
  ])
  assert.deepEqual(stack.map((x) => x.tab.key), ['k1', 'k2'], 'drafts skipped and k1 deduplicated to top')
  assert.equal(stack[0].wasPinned, true)
  assert.equal(stack[0].groupId, 'g2')

  // Enforce MAX_CLOSED_TABS = 20 cap.
  const many = Array.from({ length: 25 }, (_, i) => mkEntry(`m-${i}`, { closedAt: 100 + i }))
  const bounded = closed.pushClosedTabs([], many)
  assert.equal(bounded.length, closed.MAX_CLOSED_TABS)
  assert.equal(bounded[0].tab.key, 'm-24')
  assert.equal(bounded[19].tab.key, 'm-5')

  // popReopenableTab skips already-open and permanently-deleted sessions, and enforces pin run boundary.
  const popStack = [
    mkEntry('open-now', { groupId: 'g1', index: 0 }),
    mkEntry('deleted-sess', { s: 'gone-s', groupId: 'g1', index: 1 }),
    mkEntry('unpinned-orig0', { s: 'live-s1', groupId: 'g1', index: 0, wasPinned: false }),
    mkEntry('pinned-orig9', { s: 'live-s2', groupId: 'g2', index: 9, wasPinned: true }),
  ]

  const groups = [
    {
      id: 'g1',
      tabs: [
        { key: 'p1', pinned: true },
        { key: 'p2', pinned: true },
        { key: 'open-now', pinned: false },
      ],
    },
  ]

  const r1 = closed.popReopenableTab(popStack, new Set(['open-now', 'p1', 'p2']), {
    validSessionKeys: new Set(['live-s1', 'live-s2']),
    groups,
    activeGroupId: 'g1',
  })
  assert.equal(r1.entry?.tab.key, 'unpinned-orig0')
  assert.equal(r1.targetGroupId, 'g1')
  assert.equal(r1.fellBackToActiveGroup, false)
  assert.equal(r1.insertIndex, 2, 'unpinned tab must never insert inside leading 2-tab pinned run')

  // Next pop: original groupId 'g2' no longer exists -> falls back to activeGroupId 'g1' & stays inside pinned run [0..2].
  const r2 = closed.popReopenableTab(r1.nextStack, new Set(['open-now', 'p1', 'p2', 'unpinned-orig0']), {
    validSessionKeys: new Set(['live-s1', 'live-s2']),
    groups,
    activeGroupId: 'g1',
  })
  assert.equal(r2.entry?.tab.key, 'pinned-orig9')
  assert.equal(r2.targetGroupId, 'g1')
  assert.equal(r2.fellBackToActiveGroup, true)
  assert.equal(r2.insertIndex, 2, 'pinned tab clamped to pinned run boundary [0..pinnedCount]')
  assert.deepEqual(r2.nextStack, [])

  // Round-3 Fix 3: 60s-old closed tab A + brief partial list [B] during gateway restart
  // must preserve A via firstObservedMissingAt (NOT closedAt), reopen B, then reopen A once [A, B] returns.
  const t0 = 1_000_000
  const stackAB = [
    mkEntry('k-a', { s: 'sess-a', groupId: 'g1', index: 1, closedAt: t0 - 60_000 }),
    mkEntry('k-b', { s: 'sess-b', groupId: 'g1', index: 2, closedAt: t0 - 50_000 }),
  ]
  const closedMiss = new Map()
  const partialLive = new Set(['k-b'])
  closed.syncClosedMissingSince(['k-a', 'k-b'], partialLive, true, closedMiss, t0)
  assert.equal(closedMiss.get('k-a'), t0, 'first observed absence recorded at t0, not closedAt')
  assert.equal(closedMiss.has('k-b'), false)

  const popPartial = closed.popReopenableTab(stackAB, new Set(), {
    classifyEntry: (e) =>
      closed.classifyClosedTabAvailability({
        key: e.tab.key,
        goneKeys: new Set(),
        liveKeys: partialLive,
        summariesMissing: false,
        entriesEmpty: false,
        firstObservedMissingAt: closedMiss.get(e.tab.key),
        nowMs: t0 + 2_000,
      }),
    groups,
    activeGroupId: 'g1',
  })
  assert.equal(popPartial.entry?.tab.key, 'k-b', 'valid tab B reopens while uncertain 60s-old tab A is skipped')
  assert.deepEqual(
    popPartial.nextStack.map((x) => x.tab.key),
    ['k-a'],
    '60s-old tab A MUST stay preserved in nextStack during brief partial list',
  )

  // Gateway finishes recovering -> [A, B] returns -> A clears missing timestamp and reopens cleanly!
  const recoveredLive = new Set(['k-a', 'k-b'])
  closed.syncClosedMissingSince(['k-a'], recoveredLive, true, closedMiss, t0 + 4_000)
  assert.equal(closedMiss.has('k-a'), false, 'recovery clears missing timestamp')
  const popRecovered = closed.popReopenableTab(popPartial.nextStack, new Set(['k-b']), {
    classifyEntry: (e) =>
      closed.classifyClosedTabAvailability({
        key: e.tab.key,
        goneKeys: new Set(),
        liveKeys: recoveredLive,
        summariesMissing: false,
        entriesEmpty: false,
        firstObservedMissingAt: closedMiss.get(e.tab.key),
        nowMs: t0 + 4_000,
      }),
    groups,
    activeGroupId: 'g1',
  })
  assert.equal(popRecovered.entry?.tab.key, 'k-a', 'tab A reopens once gateway returns [A, B]')
  assert.deepEqual(popRecovered.nextStack, [])

  // Confirmed absence >= 15s on ready non-empty list DOES mark confirmed_gone.
  closed.syncClosedMissingSince(['k-gone'], new Set(['k-b']), true, closedMiss, t0)
  assert.equal(
    closed.classifyClosedTabAvailability({
      key: 'k-gone',
      goneKeys: new Set(),
      liveKeys: new Set(['k-b']),
      summariesMissing: false,
      entriesEmpty: false,
      firstObservedMissingAt: closedMiss.get('k-gone'),
      nowMs: t0 + 15_000,
    }),
    'confirmed_gone',
  )
  // Empty list resets missing map so gateway restart never ages out closed tabs.
  closed.syncClosedMissingSince(['k-gone'], new Set(), true, closedMiss, t0 + 15_000)
  assert.equal(closedMiss.size, 0)

  // Round-4 Fix 2: Session in 'reconnecting' for 16s must NOT tick the 15s missing clock;
  // once it transitions back to 'running' with partial list [B], A gets a fresh 15s grace!
  const reconMiss = new Map()
  closed.syncClosedMissingSince(['k-a'], new Set(['k-b']), true, reconMiss, t0, new Set(['k-a']))
  assert.equal(reconMiss.has('k-a'), false, 'reconnecting session must not record missing timestamp')
  closed.syncClosedMissingSince(['k-a'], new Set(['k-b']), true, reconMiss, t0 + 16_000, new Set(['k-a']))
  assert.equal(reconMiss.has('k-a'), false, 'still reconnecting after 16s -> timer stays clear')
  // Transitions to running at t0 + 16_000 while still missing from partial list [B]
  closed.syncClosedMissingSince(['k-a'], new Set(['k-b']), true, reconMiss, t0 + 16_000, new Set())
  assert.equal(reconMiss.get('k-a'), t0 + 16_000, '15s grace starts fresh when reconnecting ends')
  const popAfterRecon = closed.popReopenableTab(stackAB, new Set(), {
    classifyEntry: (e) =>
      closed.classifyClosedTabAvailability({
        key: e.tab.key,
        goneKeys: new Set(),
        liveKeys: new Set(['k-b']),
        summariesMissing: false,
        entriesEmpty: false,
        firstObservedMissingAt: reconMiss.get(e.tab.key),
        nowMs: t0 + 25_000,
      }),
    groups,
    activeGroupId: 'g1',
  })
  assert.equal(popAfterRecon.entry?.tab.key, 'k-b')
  assert.deepEqual(
    popAfterRecon.nextStack.map((x) => x.tab.key),
    ['k-a'],
    'A is still within fresh 15s grace after 16s reconnect and must NOT be dropped',
  )
  assert.equal(
    closed.classifyClosedTabAvailability({
      key: 'k-a',
      goneKeys: new Set(),
      liveKeys: new Set(['k-b']),
      summariesMissing: false,
      entriesEmpty: false,
      firstObservedMissingAt: reconMiss.get('k-a'),
      nowMs: t0 + 31_000,
    }),
    'confirmed_gone',
    'after full 15s post-reconnect absence, A becomes confirmed_gone',
  )
}

// ============================================================================
// 4. Multi-Provider Quota Math & Progressive Collapse (quotaDisplay.ts)
// ============================================================================
{
  const quotaUrl = loadTs('../src/terminal/quotaDisplay.ts')
  const q = await import(quotaUrl)

  // Persistence helpers.
  const storeMap = new Map()
  const mockStore = {
    getItem: (k) => storeMap.get(k) ?? null,
    setItem: (k, v) => storeMap.set(k, v),
  }
  assert.equal(q.readQuotaDisplayMode(mockStore), 'remaining')
  q.writeQuotaDisplayMode('used', mockStore)
  assert.equal(q.readQuotaDisplayMode(mockStore), 'used')
  assert.equal(q.toggleQuotaDisplayMode('used'), 'remaining')
  mockStore.setItem(q.QUOTA_DISPLAY_MODE_KEY, 'corrupt')
  assert.equal(q.readQuotaDisplayMode(mockStore), 'remaining')

  // Non-finite / null / undefined NEVER fabricate 100% remaining.
  for (const bad of [null, undefined, NaN, Infinity, -Infinity]) {
    const u = q.formatQuotaPercent(bad, 'used')
    const r = q.formatQuotaPercent(bad, 'remaining')
    assert.deepEqual(u, { text: '—', usedRounded: null, shownPct: null, tone: 'normal' })
    assert.deepEqual(r, { text: '—', usedRounded: null, shownPct: null, tone: 'normal' })
  }

  // Tone ALWAYS derived from used percentage (never flipped in remaining mode).
  assert.deepEqual(q.formatQuotaPercent(85, 'used'), { text: '85%', usedRounded: 85, shownPct: 85, tone: 'warn' })
  assert.deepEqual(q.formatQuotaPercent(85, 'remaining'), { text: '15%', usedRounded: 85, shownPct: 15, tone: 'warn' })
  assert.deepEqual(q.formatQuotaPercent(96, 'remaining'), { text: '4%', usedRounded: 96, shownPct: 4, tone: 'danger' })
  assert.deepEqual(q.formatQuotaPercent(5, 'remaining'), { text: '95%', usedRounded: 5, shownPct: 95, tone: 'normal' })
  assert.deepEqual(q.formatQuotaPercent(10, 'remaining', { limited: true }), {
    text: '90%',
    usedRounded: 10,
    shownPct: 90,
    tone: 'danger',
  })

  // Progressive collapse: drops trailing non-urgent (<80%) providers first, preserving urgent >=80%.
  const providers = [
    { provider: 'claude', usedPct: 30 },
    { provider: 'codex', usedPct: 88 },
    { provider: 'gemini', usedPct: 40 },
    { provider: 'copilot', usedPct: 96 },
  ]
  const c2 = q.selectVisibleStatusProviders(providers, 2)
  assert.deepEqual(c2.visible.map((p) => p.provider), ['codex', 'copilot'])
  assert.deepEqual(c2.overflow.map((p) => p.provider), ['claude', 'gemini'])
  assert.equal(c2.overflowCount, 2)
  assert.equal(c2.hasUrgentOverflow, false)

  // Trailing non-urgent dropped before earlier non-urgent.
  const c3 = q.selectVisibleStatusProviders(providers, 3)
  assert.deepEqual(c3.visible.map((p) => p.provider), ['claude', 'codex', 'copilot'])
  assert.deepEqual(c3.overflow.map((p) => p.provider), ['gemini'])

  // All urgent providers ALWAYS stay visible even if count > maxSlots.
  const allUrgent = [
    { provider: 'claude', usedPct: 82 },
    { provider: 'codex', usedPct: 91 },
    { provider: 'gemini', usedPct: 97 },
  ]
  const cu = q.selectVisibleStatusProviders(allUrgent, 2)
  assert.deepEqual(cu.visible.map((p) => p.provider), ['claude', 'codex', 'gemini'])
  assert.equal(cu.overflowCount, 0)
}

// ============================================================================
// 5. Floating Single-Line Desktop Dictation Capsule (DictationBar.tsx)
// ============================================================================
{
  const sendTextUrl = loadTs('../src/terminal/sendText.ts')
  const speechLogicUrl = loadTs('../src/speech/logic.ts', { '../terminal/sendText': sendTextUrl })
  const dictBarUrl = loadTs(
    '../src/speech/DictationBar.tsx',
    {
      react: reactStubUrl,
      'lucide-react': lucideStubUrl,
      '../i18n': i18nUrl,
      './logic': speechLogicUrl,
    },
    true,
  )
  const { DictationBar } = await import(dictBarUrl)

  const anchor = { draftKey: 'k1', snapshot: '/home/dev/project', selectionStart: 0, selectionEnd: 0 }
  const fakeAudio = { blob: new Blob(['wav']), durationMs: 5200 }
  const makeCtrl = (state, extra = {}) => ({
    config: { available: true, max_seconds: 120 },
    visible: true,
    supported: true,
    state,
    busy: state.phase === 'recording' || state.phase === 'transcribing',
    toggle: () => {},
    confirmNotice: () => {},
    cancelNotice: () => {},
    finish: () => {},
    cancel: () => {},
    transcribeInterrupted: () => {},
    retry: () => {},
    insertPending: () => {},
    copyPending: async () => true,
    undoInsert: () => {},
    focusComposer: () => {},
    replacePrompt: false,
    replaceAndRecord: () => {},
    confirmDiscard: false,
    requestDiscard: () => {},
    cancelDiscard: () => {},
    handleEscape: () => false,
    dismiss: () => {},
    ...extra,
  })

  i18n.setLang('zh-CN')
  // Desktop recording -> compact floating capsule with meter, listening status, timer, cancel & finish.
  const recHtml = renderToStaticMarkup(
    React.createElement(DictationBar, {
      dictation: makeCtrl({
        phase: 'recording',
        anchor,
        elapsedMs: 5200,
        maxSeconds: 120,
        rms: 0.25,
        nearLimit: false,
      }),
    }),
  )
  assert.ok(recHtml.includes('is-floating-capsule'), 'desktop recording uses floating capsule')
  assert.ok(recHtml.includes('data-speech-layout="capsule"'))
  assert.ok(recHtml.includes('speech-meter'))
  assert.ok(recHtml.includes('正在聆听'))
  assert.ok(recHtml.includes('0:05'))
  assert.ok(recHtml.includes('取消') && recHtml.includes('完成'))

  // Desktop transcribing -> capsule normally; expanded when confirmCancelTranscribe is active.
  const trHtml = renderToStaticMarkup(
    React.createElement(DictationBar, {
      dictation: makeCtrl({ phase: 'transcribing', anchor, audio: fakeAudio, retryCount: 0 }),
    }),
  )
  assert.ok(trHtml.includes('is-floating-capsule'))
  assert.ok(trHtml.includes(i18n.t('speech.transcribing')))

  const trConfirmHtml = renderToStaticMarkup(
    React.createElement(DictationBar, {
      dictation: makeCtrl(
        { phase: 'transcribing', anchor, audio: fakeAudio, retryCount: 0 },
        { confirmDiscard: true },
      ),
    }),
  )
  assert.ok(trConfirmHtml.includes('is-floating-expanded'), 'cancel-transcribe confirmation switches to expanded card')

  // Desktop pending + replacePrompt -> expanded card with left-fade overflow protection & replace-warn preserved.
  const pendHtml = renderToStaticMarkup(
    React.createElement(DictationBar, {
      dictation: makeCtrl({ phase: 'pending', text: 'check /home/dev/app/main.ts' }, { replacePrompt: true }),
    }),
  )
  assert.ok(pendHtml.includes('is-floating-expanded'))
  assert.ok(pendHtml.includes('speech-pending-text is-fade-scroll'))
  assert.ok(pendHtml.includes('data-speech-replace-warn'))

  // Touch device stays inline (neither capsule nor floating expanded).
  const touchHtml = renderToStaticMarkup(
    React.createElement(DictationBar, {
      dictation: makeCtrl({
        phase: 'recording',
        anchor,
        elapsedMs: 5200,
        maxSeconds: 120,
        rms: 0.25,
        nearLimit: false,
      }),
      isTouch: true,
    }),
  )
  assert.ok(touchHtml.includes('data-speech-layout="inline"'))
  assert.equal(touchHtml.includes('is-floating-capsule'), false)
}

// ============================================================================
// 6. Partial-Field Undo Toast in SchemePicker.tsx (P0-3)
// ============================================================================
{
  let livePrefs = {
    theme: 'dark',
    termTheme: 'corral-dark',
    termThemeDark: 'corral-dark',
    termThemeLight: 'corral-light',
    fontSize: 14,
    chime: 'all',
  }
  const setPrefsCalls = []
  globalThis.__TEST_PREFS_STATE__ = {
    get: () => livePrefs,
    set: (patch) => {
      setPrefsCalls.push(patch)
      livePrefs = { ...livePrefs, ...patch }
    },
  }

  const prefsStubUrl = `data:text/javascript;base64,${Buffer.from(
    `export const getPrefs = () => globalThis.__TEST_PREFS_STATE__.get()
export const setPrefs = (p) => globalThis.__TEST_PREFS_STATE__.set(p)
export const usePrefs = () => globalThis.__TEST_PREFS_STATE__.get()
export const isDark = () => true
export const termScheme = () => ({ id: 'corral-dark', name: 'Corral Dark', dark: true, theme: { background: '#000', foreground: '#fff', red: '#f00', green: '#0f0', yellow: '#ff0', blue: '#00f', magenta: '#f0f', cyan: '#0ff' } })
`,
  ).toString('base64')}`

  const uiStubUrl = `data:text/javascript;base64,${Buffer.from(
    `const React = globalThis.__TEST_REACT__
export function Dialog(p) { return React.createElement('div', null, p.children) }
export const useToast = () => () => {}
`,
  ).toString('base64')}`

  const themesStubUrl = `data:text/javascript;base64,${Buffer.from(
    `export const corralDark = { id: 'corral-dark', name: 'Corral Dark', dark: true, theme: {} }
export const corralLight = { id: 'corral-light', name: 'Corral Light', dark: false, theme: {} }
export const allSchemes = [corralDark, corralLight]
`,
  ).toString('base64')}`

  const schemePickerUrl = loadTs(
    '../src/terminal/SchemePicker.tsx',
    {
      react: reactStubUrl,
      'lucide-react': lucideStubUrl,
      '../i18n': i18nUrl,
      '../prefs': prefsStubUrl,
      '../components/ui': uiStubUrl,
      './themes': themesStubUrl,
    },
    true,
  )
  const { makePrefsUndoPatch, applyPrefsPatchWithUndo } = await import(schemePickerUrl)

  // Captures ONLY changed keys and leaves concurrent edits to unrelated prefs intact.
  const undo = makePrefsUndoPatch(livePrefs, { termTheme: 'dracula' })
  assert.deepEqual(undo.changedKeys, ['termTheme'])
  assert.deepEqual(undo.prevPatch, { termTheme: 'corral-dark' })
  assert.deepEqual(undo.nextPatch, { termTheme: 'dracula' })

  // Simulate applying patch + concurrent unrelated edit (fontSize: 18, chime: 'off').
  const afterConcurrent = { ...livePrefs, termTheme: 'dracula', fontSize: 18, chime: 'off' }
  const revert = undo.computeRevert(afterConcurrent)
  assert.deepEqual(revert, { termTheme: 'corral-dark' }, 'undo must ONLY revert termTheme, never touch fontSize/chime')

  // If user subsequently picked another scheme ('nord'), stale undo MUST return null.
  assert.equal(undo.computeRevert({ ...afterConcurrent, termTheme: 'nord' }), null)

  // End-to-end applyPrefsPatchWithUndo test.
  const toasts = []
  const fakeToast = Object.assign(
    (msg, err, action) => {
      toasts.push({ msg, err, action })
      return () => {}
    },
    { notice: () => () => {}, clear: () => {} },
  )

  // Picking already-active value does NOT emit a toast or call setPrefs.
  assert.equal(applyPrefsPatchWithUndo({ termTheme: 'corral-dark' }, 'noop', fakeToast), false)
  assert.equal(toasts.length, 0)
  assert.equal(setPrefsCalls.length, 0)

  // Picking new scheme writes delta, shows Undo toast, and Undo preserves concurrent fontSize change.
  i18n.setLang('zh-CN')
  assert.equal(
    applyPrefsPatchWithUndo({ termTheme: 'dracula' }, i18n.t('scheme.switchedToast', { name: 'Dracula' }), fakeToast),
    true,
  )
  assert.equal(livePrefs.termTheme, 'dracula')
  assert.equal(toasts.length, 1)
  assert.equal(toasts[0].msg, '已切换终端配色为「Dracula」')
  assert.equal(toasts[0].action.label, '撤销')

  // Concurrent unrelated pref change before clicking Undo.
  livePrefs = { ...livePrefs, fontSize: 20, chime: 'off' }
  toasts[0].action.run()
  assert.equal(livePrefs.termTheme, 'corral-dark', 'termTheme reverted')
  assert.equal(livePrefs.fontSize, 20, 'concurrent fontSize preserved')
  assert.equal(livePrefs.chime, 'off', 'concurrent chime preserved')
  assert.deepEqual(setPrefsCalls[setPrefsCalls.length - 1], { termTheme: 'corral-dark' })
}

// ============================================================================
// 7. Bilingual i18n keys verification (zh-CN + en)
// ============================================================================
{
  const requiredKeys = [
    'convo.copiedPath',
    'turnEdits.summary',
    'turnEdits.summaryOne',
    'turnEdits.openDiff',
    'subwait.runningCount',
    'subwait.openSplit',
    'workerSplit.runningHint',
    'workerSplit.countdownHint',
    'workerSplit.keepOpen',
    'workerSplit.closeNow',
    'quota.modeUsed',
    'quota.modeRemaining',
    'quota.maxAccountNote',
    'scheme.switchedToast',
    'theme.switchedToast',
    'tabs.reopenClosed',
    'speech.listening',
    'files.newFolder',
    'files.untitledFolder',
    'files.collapseAll',
    'files.filterOrPathPlaceholder',
    'files.goPath',
    'files.dragCrossHostErr',
    'files.hostAuthRequired',
    'files.hostKeyUntrusted',
    'preview.fit',
    'preview.actualSize',
    'preview.fullscreen',
    'preview.backToFiles',
  ]
  for (const lang of ['zh-CN', 'en']) {
    i18n.setLang(lang)
    for (const key of requiredKeys) {
      const val = i18n.t(key, { n: 2, name: 'Demo', time: '1:42', branch: 'main' })
      assert.ok(typeof val === 'string' && val.length > 0 && val !== key, `${lang} missing or untranslated key: ${key}`)
    }
  }
}

// ============================================================================
// 8. Round-1 Review P1-2 & P1-4: worker lifecycle normalization & commit-time status guard
// ============================================================================
{
  const ws = await import(loadTs('../src/terminal/workerSplitAutoClose.ts'))
  assert.equal(ws.normalizeWorkerLifecycleStatus('busy'), 'active')
  assert.equal(ws.normalizeWorkerLifecycleStatus('working'), 'active')
  assert.equal(ws.normalizeWorkerLifecycleStatus('waiting'), 'blocked')
  assert.equal(ws.normalizeWorkerLifecycleStatus('blocked'), 'blocked')
  assert.equal(ws.normalizeWorkerLifecycleStatus('done'), 'settled')
  assert.equal(ws.normalizeWorkerLifecycleStatus('idle'), 'settled')
  assert.equal(ws.normalizeWorkerLifecycleStatus('failed'), 'settled')
  assert.equal(ws.normalizeWorkerLifecycleStatus(''), 'unknown')
  assert.equal(ws.normalizeWorkerLifecycleStatus(undefined), 'unknown')
  assert.equal(ws.normalizeWorkerLifecycleStatus(null), 'unknown')

  const id = { tabId: 't-sec', groupId: 'g-2', childKey: 'child-1', parentKey: 'parent-1' }
  let st = ws.createWorkerSplitAutoCloseState()
  // Live session status 'busy' must arm as active, and 'waiting' must keep suspended.
  st = ws.registerWorkerSplit(st, { identity: id, autoCloseEligible: true, status: 'busy', nowMs: 1000 })
  assert.equal(ws.getWorkerSplitEntry(st, 't-sec', 'child-1')?.observedActive, true)
  st = ws.syncWorkerSplitStatus(st, { identity: id, status: 'waiting', nowMs: 2000 })
  assert.equal(ws.getWorkerSplitEntry(st, 't-sec', 'child-1')?.deadlineMs, null)
  // Settling into 'idle' starts grace countdown.
  st = ws.syncWorkerSplitStatus(st, { identity: id, status: 'idle', nowMs: 3000 })
  const armed = ws.getWorkerSplitEntry(st, 't-sec', 'child-1')
  assert.equal(armed?.deadlineMs, 3000 + ws.GRACE_MS)

  const snapBase = {
    visibleGroups: [
      { id: 'g-1', frontTabId: 't-pri', tabs: [{ id: 't-pri', key: 'parent-1' }] },
      { id: 'g-2', frontTabId: 't-sec', tabs: [{ id: 't-sec', key: 'child-1' }] },
    ],
    primaryGroupId: 'g-1',
    isBlockedOnInput: false,
  }
  // P1-4: if live child status flipped back to 'busy', 'waiting', or '' (missing) right at expiry,
  // shouldCommitWorkerSplitClose MUST return false even before sync effect updates entry.lastStatus!
  assert.equal(ws.shouldCommitWorkerSplitClose(armed, { ...snapBase, currentChildStatus: 'busy' }, 3000 + ws.GRACE_MS + 1), false)
  assert.equal(ws.shouldCommitWorkerSplitClose(armed, { ...snapBase, currentChildStatus: 'waiting' }, 3000 + ws.GRACE_MS + 1), false)
  assert.equal(ws.shouldCommitWorkerSplitClose(armed, { ...snapBase, currentChildStatus: '' }, 3000 + ws.GRACE_MS + 1), false)
  assert.equal(ws.shouldCommitWorkerSplitClose(armed, { ...snapBase, currentChildStatus: 'idle' }, 3000 + ws.GRACE_MS + 1), true)

  // Round-2 P1-4: reconcileWorkerLifecycleStatus prevents stale liveStatus='idle' from masking row.status='working'|'blocked'.
  assert.equal(ws.reconcileWorkerLifecycleStatus('idle', 'working', true), 'active')
  assert.equal(ws.reconcileWorkerLifecycleStatus('idle', 'blocked', true), 'blocked')
  assert.equal(ws.reconcileWorkerLifecycleStatus('busy', 'idle', true), 'active')
  assert.equal(ws.reconcileWorkerLifecycleStatus('waiting', 'working', true), 'blocked')
  assert.equal(ws.reconcileWorkerLifecycleStatus('idle', 'done', true), 'settled')
  assert.equal(ws.reconcileWorkerLifecycleStatus('idle', 'idle', false), 'unknown')
  assert.equal(ws.reconcileWorkerLifecycleStatus(undefined, undefined, true), 'unknown')

  // Round-2 P1-3: Unsent draft (armedOnOpenWhileRunning=false, reconciled status='settled'/'idle') MUST NOT arm auto-close!
  let unsentState = ws.createWorkerSplitAutoCloseState()
  unsentState = ws.registerWorkerSplit(unsentState, {
    identity: id,
    autoCloseEligible: false,
    status: 'idle',
    armedOnOpenWhileRunning: false,
    nowMs: 10_000,
  })
  const unsentEntry = ws.getWorkerSplitEntry(unsentState, 't-sec', 'child-1')
  assert.equal(unsentEntry?.deadlineMs, null)
  assert.equal(ws.shouldCommitWorkerSplitClose(unsentEntry, { ...snapBase, currentChildStatus: 'idle' }, 10_000 + ws.GRACE_MS + 5000), false)
}

// ============================================================================
// 9. Round-2 P1-1 & P1-7 Runtime Behavioral Tests
// ============================================================================
{
  // P1-1: resolveNewAgentBrowseTarget matches actual launch target 1-to-1.
  const nap = await import(loadTs('../src/terminal/newAgentPolicy.ts'))
  // Explicitly selected existing session -> session API (preferHostApi: false).
  assert.deepEqual(
    nap.resolveNewAgentBrowseTarget({
      chosenSessionId: 'sess-existing',
      chosenSessionHostId: 10,
      activeHostId: 10,
      hostAuth: 'key',
      helperSessionId: 'sess-existing',
      helperSessionHostId: 10,
    }),
    { sessionId: 'sess-existing', hostId: 10, preferHostApi: false },
  )
  // Creating new session on host -> host API (sessionId: undefined, preferHostApi: true), even if helperSession exists.
  assert.deepEqual(
    nap.resolveNewAgentBrowseTarget({
      chosenSessionId: undefined,
      activeHostId: 10,
      hostAuth: 'key',
      helperSessionId: 'sess-stale-old-ip',
      helperSessionHostId: 10,
    }),
    { sessionId: undefined, hostId: 10, preferHostApi: true },
  )
  // Interactive-ask-only host without chosen session -> falls back to helperSessionId.
  assert.deepEqual(
    nap.resolveNewAgentBrowseTarget({
      chosenSessionId: undefined,
      activeHostId: 10,
      hostAuth: 'ask',
      helperSessionId: 'sess-ask-helper',
      helperSessionHostId: 10,
    }),
    { sessionId: 'sess-ask-helper', hostId: 10, preferHostApi: false },
  )

  // P1-7: popReopenableTab preserves 'uncertain' entries in nextStack (both empty list and partial list [A uncertain, B valid]).
  const draftPolicyUrl = loadTs('../src/terminal/draftTabPolicy.ts')
  const cts = await import(loadTs('../src/terminal/closedTabsStack.ts', { './draftTabPolicy': draftPolicyUrl }))
  const entryA = {
    tab: { id: 'tA', key: 'hostA|p1', s: 'sA', title: 'Host A' },
    groupId: 'g1',
    index: 0,
    wasPinned: true,
    closedAt: 1000,
  }
  const entryB = {
    tab: { id: 'tB', key: 'hostB|p1', s: 'sB', title: 'Host B' },
    groupId: 'g1',
    index: 1,
    wasPinned: true,
    closedAt: 2000,
  }
  const entryGone = {
    tab: { id: 'tX', key: 'hostX|p1', s: 'sX', title: 'Host X' },
    groupId: 'g1',
    index: 2,
    wasPinned: true,
    closedAt: 500,
  }
  // MRU stack: [entryA (uncertain), entryGone (confirmed_gone), entryB (valid)]
  const stackPartial = [entryA, entryGone, entryB]
  const popPartial = cts.popReopenableTab(stackPartial, new Set(), {
    classifyKey: (k) => (k === 'hostA|p1' ? 'uncertain' : k === 'hostB|p1' ? 'valid' : 'confirmed_gone'),
  })
  assert.equal(popPartial.entry?.tab.key, 'hostB|p1', 'must skip uncertain A & confirmed_gone X to reopen valid B')
  assert.deepEqual(
    popPartial.nextStack.map((e) => e.tab.key),
    ['hostA|p1'],
    'must preserve uncertain A in nextStack while dropping confirmed_gone X',
  )

  // Empty/reconnecting host list -> all entries uncertain -> returns null entry but keeps stack intact!
  const popAllUncertain = cts.popReopenableTab([entryA, entryB], new Set(), {
    classifyKey: () => 'uncertain',
  })
  assert.equal(popAllUncertain.entry, null)
  assert.deepEqual(
    popAllUncertain.nextStack.map((e) => e.tab.key),
    ['hostA|p1', 'hostB|p1'],
    'empty/reconnecting list must preserve entire closed tab stack',
  )
}

console.log('orca5 modules unit & render tests: all passed')
