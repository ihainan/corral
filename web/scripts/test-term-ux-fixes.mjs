import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

const i18nStubUrl = toDataUrl("export const t = (k) => k\n")
const sessionNameUrl = toDataUrl(
  transpile(readSrc('../src/terminal/sessionName.ts')).replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nStubUrl}'`),
)
const endPolicyUrl = toDataUrl(
  transpile(readSrc('../src/terminal/endSessionPolicy.ts')).replace(
    /from\s+['"]\.\/sessionName['"]/,
    `from '${sessionNameUrl}'`,
  ),
)
const wheelPolicyUrl = toDataUrl(transpile(readSrc('../src/terminal/wheelPolicy.ts')))
const endedBannerUrl = toDataUrl(
  transpile(readSrc('../src/terminal/endedBanner.ts')).replace(
    /from\s+['"]\.\/wheelPolicy['"]/,
    `from '${wheelPolicyUrl}'`,
  ),
)
const tabClosePolicyUrl = toDataUrl(
  transpile(readSrc('../src/terminal/tabClosePolicy.ts')).replace(
    /from\s+['"]\.\/endSessionPolicy['"]/,
    `from '${endPolicyUrl}'`,
  ),
)

const { shouldBlockAlternateWheel, inferSessionPersistence } = await import(wheelPolicyUrl)
const { endedBannerModel, looksDetachedFromTerminalTail } = await import(endedBannerUrl)
const {
  nextRouteAfterClosingTab,
  nextRouteAfterBatchClose,
  partitionBatchCloseResults,
  batchClosePolicy,
} = await import(tabClosePolicyUrl)
const { sessionClosePolicy, endRemoteSessionKeys, adminEndSessionToastKey } = await import(endPolicyUrl)

const i18nSrc = readSrc('../src/i18n.ts')
const terminalSrc = readSrc('../src/pages/Terminal.tsx')
const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
const accessBadgeSrc = readSrc('../src/components/AccessTierBadge.tsx')
const endConfirmSrc = readSrc('../src/terminal/EndSessionConfirm.tsx')
const adminSrc = readSrc('../src/pages/Admin.tsx')
const admin2Src = readSrc('../src/pages/AdminPhase2.tsx')

// --- 001: tmux/herdr wheel & touch scroll never become Up/Down arrow keys ---
{
  // tmux & herdr in alternate buffer without mouse tracking (or x10, or Shift held): ALWAYS blocked
  for (const persistence of ['tmux', 'herdr']) {
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'alternate', mouseTrackingMode: 'none', shiftKey: false }),
      true,
    )
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'alternate', mouseTrackingMode: 'x10', shiftKey: false }),
      true,
    )
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'alternate', mouseTrackingMode: 'drag', shiftKey: true }),
      true,
    )
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'alternate', mouseTrackingMode: 'any', shiftKey: true }),
      true,
    )
    // When mouse tracking handles wheel (vt200/drag/any without Shift), let xterm emit SGR wheel reports to tmux/herdr
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'alternate', mouseTrackingMode: 'vt200', shiftKey: false }),
      false,
    )
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'alternate', mouseTrackingMode: 'drag', shiftKey: false }),
      false,
    )
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'alternate', mouseTrackingMode: 'any', shiftKey: false }),
      false,
    )
    // Normal buffer scrolls local scrollback safely
    assert.equal(
      shouldBlockAlternateWheel({ persistence, bufferType: 'normal', mouseTrackingMode: 'none', shiftKey: false }),
      false,
    )
  }
  // Plain SSH terminal keeps default behavior
  assert.equal(
    shouldBlockAlternateWheel({ persistence: 'none', bufferType: 'alternate', mouseTrackingMode: 'none', shiftKey: false }),
    false,
  )
  assert.equal(
    shouldBlockAlternateWheel({ persistence: undefined, bufferType: 'alternate', mouseTrackingMode: 'none', shiftKey: false }),
    false,
  )

  // Persistence inference before session info arrives
  assert.equal(inferSessionPersistence('tmux', 'shell'), 'tmux')
  assert.equal(inferSessionPersistence(undefined, 'tmux'), 'tmux')
  assert.equal(inferSessionPersistence(undefined, 'tmux_new'), 'tmux')
  assert.equal(inferSessionPersistence(undefined, 'herdr'), 'herdr')
  assert.equal(inferSessionPersistence(undefined, 'herdr_new'), 'herdr')
  assert.equal(inferSessionPersistence(undefined, 'shell'), 'none')
  assert.equal(inferSessionPersistence(undefined, undefined), undefined)

  // Terminal.tsx calls shouldBlockAlternateWheel before !e.isTrusted and fetches tmux scrollback
  const wheelBlockIdx = terminalSrc.indexOf('shouldBlockAlternateWheel(')
  const trustedCheckIdx = terminalSrc.indexOf('if (!e.isTrusted || mode === \'none\'')
  assert.ok(wheelBlockIdx > 0 && trustedCheckIdx > wheelBlockIdx, 'wheel guard must run before !e.isTrusted check so touch wheel events are guarded too')
  assert.match(terminalSrc, /\/scrollback/)
}

// --- 003: disconnect vs end wording & danger styling ---
{
  assert.equal(sessionClosePolicy({ persistence: 'tmux' }).danger, false)
  assert.equal(sessionClosePolicy({ persistence: 'herdr' }).danger, false)
  assert.equal(sessionClosePolicy({ persistence: 'none' }).danger, true)
  assert.equal(endRemoteSessionKeys('tmux').titleKey, 'tabs.endTmuxTitle')
  assert.equal(endRemoteSessionKeys('herdr').titleKey, 'tabs.stopHerdrTitle')
  assert.match(terminalSrc, /sessionClosePolicy\(info\)/)
  assert.match(tabsSrc, /sessionClosePolicy\(closing\)/)
  assert.match(endConfirmSrc, /endRemoteSessionKeys\(meta\.kind\)/)
}

// --- 020: "New herdr session" button and note explaining current tmux stays untouched ---
{
  assert.match(accessBadgeSrc, /item\.id === 'tmux_on_herdr_host'[\s\S]*access\.act\.newHerdrNote/)
  assert.ok(i18nSrc.includes("'access.act.reopenHerdr': '新建 herdr 会话'"), 'zh reopenHerdr updated')
  assert.ok(i18nSrc.includes("'access.act.reopenHerdr': 'New herdr session'"), 'en reopenHerdr updated')
  assert.ok(i18nSrc.includes("'access.act.newHerdrNote':"), 'newHerdrNote present')
}

// --- 021: ended session banner distinguishes exited vs detached vs network lost ---
{
  // tmux exited on host -> "New session with same name", no raw exit code
  assert.deepEqual(
    endedBannerModel({
      status: 'ended',
      end: { state: 'exited', code: 0, reason: '' },
      watch: false,
      gatewayStopped: false,
      adminEnded: false,
      goneByRestart: false,
      persistence: 'tmux',
      muxName: 'work',
      detached: false,
    }),
    {
      textKey: 'term.ended.tmuxExitedNamed',
      textParams: { name: 'work' },
      actionKey: 'term.newSameName',
    },
  )

  // tmux detached via Ctrl+B d -> still running on host -> "Reconnect"
  assert.equal(looksDetachedFromTerminalTail(['foo', '[detached (from session work)]', '']), true)
  assert.equal(looksDetachedFromTerminalTail(['foo', '[exited]', '']), false)
  assert.equal(looksDetachedFromTerminalTail(['[detached (from session work)]', '[exited]']), false)
  assert.deepEqual(
    endedBannerModel({
      status: 'ended',
      end: { state: 'exited', code: 0, reason: '' },
      watch: false,
      gatewayStopped: false,
      adminEnded: false,
      goneByRestart: false,
      persistence: 'tmux',
      muxName: 'work',
      detached: true,
    }),
    {
      textKey: 'term.ended.tmuxDetachedNamed',
      textParams: { name: 'work' },
      actionKey: 'term.reopen',
    },
  )

  // Network lost on tmux -> session still running -> "Reconnect"
  assert.deepEqual(
    endedBannerModel({
      status: 'ended',
      end: { state: 'lost', code: -1, reason: 'connection lost' },
      watch: false,
      gatewayStopped: false,
      adminEnded: false,
      goneByRestart: false,
      persistence: 'tmux',
      muxName: 'work',
    }),
    {
      textKey: 'term.ended.lostMux',
      actionKey: 'term.reopen',
    },
  )

  // Named & default herdr exited on host
  assert.deepEqual(
    endedBannerModel({
      status: 'ended',
      end: { state: 'exited', code: 0, reason: '' },
      watch: false,
      gatewayStopped: false,
      adminEnded: false,
      goneByRestart: false,
      persistence: 'herdr',
      muxName: 'lab',
      detached: false,
    }),
    {
      textKey: 'term.ended.herdrExitedNamed',
      textParams: { name: 'lab' },
      actionKey: 'term.newSameName',
    },
  )
  assert.deepEqual(
    endedBannerModel({
      status: 'ended',
      end: { state: 'exited', code: 0, reason: '' },
      watch: false,
      gatewayStopped: false,
      adminEnded: false,
      goneByRestart: false,
      persistence: 'herdr',
      muxName: '',
      detached: false,
    }),
    {
      textKey: 'term.ended.herdrExited',
      actionKey: 'term.newHerdr',
    },
  )

  // Plain SSH exited or lost -> "New terminal"
  assert.equal(
    endedBannerModel({
      status: 'ended',
      end: { state: 'exited', code: 0, reason: '' },
      watch: false,
      gatewayStopped: false,
      adminEnded: false,
      goneByRestart: false,
      persistence: 'none',
    }).actionKey,
    'term.newTerminal',
  )
  assert.equal(
    endedBannerModel({
      status: 'ended',
      end: { state: 'lost', code: -1, reason: 'connection lost' },
      watch: false,
      gatewayStopped: false,
      adminEnded: false,
      goneByRestart: false,
      persistence: 'none',
    }).actionKey,
    'term.newTerminal',
  )
}

// --- 051: batch close removes only succeeded tabs and reports failures ---
{
  const items = [
    { id: 'a', host_id: 1, persistence: 'tmux' },
    { id: 'b', host_id: 1, persistence: 'herdr' },
    { id: 'c', host_id: 1, persistence: 'none' },
  ]
  const results = [
    { status: 'fulfilled', value: undefined },
    { status: 'rejected', reason: { human: '网络超时' } },
    { status: 'rejected', reason: new Error('500') },
  ]
  const part = partitionBatchCloseResults(items, results, (e) => String(e?.message ?? 'failed'))
  assert.deepEqual(part.succeeded.map((x) => x.id), ['a'])
  assert.deepEqual(
    part.failed.map((f) => ({ id: f.item.id, reason: f.reason })),
    [
      { id: 'b', reason: '网络超时' },
      { id: 'c', reason: '500' },
    ],
  )

  // If current tab was NOT closed (because it failed), stay on current tab (null route)
  assert.equal(nextRouteAfterBatchClose(items, new Set(['a']), 'c', 'b'), null)
  // If current tab WAS closed, switch to kept tab
  assert.equal(nextRouteAfterBatchClose(items, new Set(['a']), 'b', 'a'), '/t/b')

  // Batch close danger & wording policy
  assert.equal(batchClosePolicy([{ persistence: 'tmux' }, { persistence: 'herdr' }]).danger, false)
  assert.equal(batchClosePolicy([{ persistence: 'none' }]).danger, true)
  assert.equal(batchClosePolicy([{ persistence: 'tmux' }, { persistence: 'none' }]).danger, true)
  assert.match(tabsSrc, /CloseManyTabsDialog/)
}

// --- 074: closing non-active tab preserves active tab and focus ---
{
  const tabs = [
    { id: 'a', host_id: 1 },
    { id: 'b', host_id: 1 },
    { id: 'c', host_id: 1 },
  ]
  // Closing B while viewing A must NOT navigate away from A
  assert.equal(nextRouteAfterClosingTab(tabs, 'b', 'a'), null)
  assert.equal(nextRouteAfterClosingTab(tabs, 'c', 'a'), null)
  // Closing active tab navigates to right neighbor, or left when last, or /t when only
  assert.equal(nextRouteAfterClosingTab(tabs, 'a', 'a'), '/t/b')
  assert.equal(nextRouteAfterClosingTab(tabs, 'b', 'b'), '/t/c')
  assert.equal(nextRouteAfterClosingTab(tabs, 'c', 'c'), '/t/b')
  assert.equal(nextRouteAfterClosingTab([{ id: 'a', host_id: 1 }], 'a', 'a'), '/t')
  assert.match(tabsSrc, /baseTabs\s*=\s*snapTabs[\s\S]*?tabsRef\.current[\s\S]*?nextRouteAfterClosingTab\(baseTabs, id, currentRef\.current, tabsRef\.current\)/)
}

// --- 060: herdr/tmux dispatched vs confirmed stop feedback ---
{
  assert.equal(adminEndSessionToastKey('dispatched'), 'admin.sessions.endDispatched')
  assert.equal(adminEndSessionToastKey('ended'), 'admin.sessions.endDone')
  assert.match(endConfirmSrc, /res\?\.status === 'dispatched' \? keys\.dispatchedKey : keys\.doneKey/)
  assert.match(adminSrc, /adminEndSessionToastKey\(res\?\.status\b/)
  assert.match(admin2Src, /adminEndSessionToastKey\(res\?\.status\b/)
}

// Verify all newly introduced i18n keys exist in BOTH zh and en
for (const key of [
  'term.tmuxScrollBlocked',
  'hosts.disconnectNamed',
  'term.disconnectNamed',
  'term.disconnectConfirmTmux',
  'term.disconnectConfirmHerdr',
  'term.closePlainConfirm',
  'term.ended.lostMux',
  'term.ended.plainExited',
  'term.ended.tmuxExited',
  'term.ended.tmuxExitedNamed',
  'term.ended.tmuxDetached',
  'term.ended.tmuxDetachedNamed',
  'term.ended.herdrExited',
  'term.ended.herdrExitedNamed',
  'term.ended.herdrDetached',
  'term.ended.herdrDetachedNamed',
  'term.newSameName',
  'term.newTmux',
  'term.newHerdr',
  'term.newTerminal',
  'tabs.disconnectTab',
  'tabs.menu.disconnectOthers',
  'tabs.menu.disconnectRight',
  'tabs.menu.endTmux',
  'tabs.menu.stopHerdr',
  'tabs.endTmuxTitle',
  'tabs.stopHerdrTitle',
  'tabs.stoppingSession',
  'tabs.endedTmux',
  'tabs.stoppedHerdr',
  'tabs.endDispatchedTmux',
  'tabs.stopDispatchedHerdr',
  'tabs.disconnectMany',
  'tabs.disconnectManyConfirm',
  'tabs.closeManyPlain',
  'tabs.closeManyPlainConfirm',
  'tabs.closeManyMixedConfirm',
  'tabs.closeManyPartialTitle',
  'tabs.closeManyPartialSummary',
  'tabs.closeManyFailedSummary',
  'tabs.retryFailed',
  'admin.sessions.endDispatched',
  'access.act.newHerdrNote',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replaceAll('.', '\\.')}'`, 'g')) ?? []
  assert.equal(matches.length, 2, `expected both zh and en entries for ${key}, got ${matches.length}`)
}

console.log('term ux fixes tests (001, 003, 020, 021, 051, 060, 074): ok')
