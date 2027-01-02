import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'

const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

async function transpileTs(code) {
  try {
    const mod = await import('node:module')
    if (typeof mod.stripTypeScriptTypes === 'function') {
      return mod.stripTypeScriptTypes(code, { mode: 'transform' })
    }
  } catch {
    /* fall back to typescript */
  }
  const { default: ts } = await import('typescript-api')
  return ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`

function makeMockStorage(initial = {}) {
  const map = new Map(Object.entries(initial))
  return {
    _map: map,
    get length() { return map.size },
    key(i) { return [...map.keys()][i] ?? null },
    getItem(k) { return map.has(k) ? map.get(k) : null },
    setItem(k, v) { map.set(k, String(v)) },
    removeItem(k) { map.delete(k) },
    clear() { map.clear() },
  }
}

const ls = makeMockStorage()
const ss = makeMockStorage()
const deletedCaches = []
const mockCaches = {
  async delete(name) {
    deletedCaches.push(name)
    return true
  },
}

globalThis.localStorage = ls
globalThis.sessionStorage = ss
globalThis.caches = mockCaches
globalThis.window = {
  localStorage: ls,
  sessionStorage: ss,
  addEventListener() {},
  removeEventListener() {},
  dispatchEvent() {},
}

// Load real storage.ts, sideState.ts, paletteLogic.ts, accessHint.ts, chimeRules.ts, and agents.ts (title/bgAck paths).
const storageMod = await import(toDataUrl(await transpileTs(readSrc('../src/storage.ts'))))
const sideStateUrl = toDataUrl(await transpileTs(readSrc('../src/terminal/sideState.ts')))
const paletteMod = await import(
  toDataUrl((await transpileTs(readSrc('../src/paletteLogic.ts'))).replace(/from\s+['"]\.\/terminal\/sideState['"]/, `from '${sideStateUrl}'`)),
)
const accessHintMod = await import(toDataUrl(await transpileTs(readSrc('../src/terminal/accessHint.ts'))))
const chimeMod = await import(toDataUrl(await transpileTs(readSrc('../src/terminal/chimeRules.ts'))))

const agentsSrc = readSrc('../src/terminal/agents.ts')
  .replace("import { useEffect, useState } from 'react'", 'const useEffect = () => {}; const useState = (v) => [typeof v === "function" ? v() : v, () => {}]')
  .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/api['"]/, 'const api = () => Promise.resolve([]); const authGen = () => 1; const onAuthChange = () => () => {}')
  .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\.\/loadRetry['"]/, 'const bindLoadRetryBrowserEvents = () => () => {}; const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); const isRetryableBootError = () => false')
  .replace("import { getPrefs, usePrefs } from '../prefs'", 'const getPrefs = () => ({ notifySubagents: "needs" }); const usePrefs = getPrefs')
  .replace("import { isPushConnected, isPushHostCovered, onPushAgents, onPushStateChange, watchPushHosts } from './pushEvents'", 'const isPushConnected = () => false; const isPushHostCovered = () => false; const onPushAgents = () => () => {}; const onPushStateChange = () => () => {}; const watchPushHosts = () => () => {}')
  .replace(/import\s+\{[^}]*\}\s+from\s+['"]\.\/pushEventsLogic['"]/, 'const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; const agentsNextPollDelay = () => 3000; const allVisibleHostsCovered = () => false; const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); const markSessionsDirty = (s) => s; const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); const succeedSessionsRead = (s) => s; const failSessionsRead = (s) => s; const isSessionsListCurrent = () => false; const needsSessionsCatchUp = () => false')
  .replace(/^import .* from '\.\/sessionName'\r?\n/m, 'const agentKey = () => ""; const sameAgentKey = () => false; const parseStableSessionIdentity = () => undefined; const resolveAgentDeepLink = () => undefined;\n')
  .replace(/^import .* from '\.\/sideState'\r?\n/m, 'const createHerdrGenTracker = () => ({ clear() {}, note() {} }); const herdrSummaryFingerprint = () => ""; const resolveAgentDisplayStatus = () => ({ primary: "unknown", mark: "", hasBg: false, bgStale: false }); const resolveHerdrKeptOverlay = () => ({});\n')
  .replace(/^import .* from '\.\/tmuxRow'\r?\n/m, 'const tmuxRowTitle = () => "";\n')
const agentsMod = await import(toDataUrl(await transpileTs(agentsSrc)))

// 1. User-scoped isolation: all user-data keys write under corral.u.<uid>.*.
storageMod.setStorageUser(101)
ls.setItem('corral.theme', 'dark')
ls.setItem('corral.lang', 'zh-CN')
ls.setItem('corral.term.screenReader', '1')
ls.setItem('corral.dock', JSON.stringify({ open: true, tab: 'files', width: 420, big: false }))
ls.setItem('corral.convoSide', '1')
ls.setItem('corral.hostOrder', 'recent')
ls.setItem('corral.prefs.last', '101')
ls.setItem('corral.prefs.101', JSON.stringify({ customKeys: [{ label: 'prod', keys: 'ssh prod' }], pinnedAgents: ['1||w1:p1'] }))
ls.setItem('corral.speech.orgNotice.101', 'p1|Org|m1')
ss.setItem('corral.drafts', JSON.stringify({ uid: 101, drafts: { s1: 'secret prompt' } }))
ss.setItem('corral.draft.legacy1', 'old draft')
ss.setItem('corral.copyShortcutHintShown', '1')
ss.setItem('corral.settingsY', '240')

// Also plant legacy unscoped keys from before the upgrade.
ls.setItem('corral.agentReadTitles.v1', JSON.stringify([['old-sess', 'Legacy secret title']]))
ls.setItem('corral.bgAck', JSON.stringify({ 'legacy|pane': 123 }))
ls.setItem('corral.sessOpen.legacySess', JSON.stringify({ kind: 'tmux', name: 'ops' }))
ls.setItem('corral.lastOpen.9', JSON.stringify({ kind: 'herdr', name: 'work' }))
ls.setItem('corral.chime.legacy', String(Date.now()))
ls.setItem('corral.thought_translate_default_notice_dismissed', '1')
ls.setItem('corral.agentWindows', JSON.stringify({ v: 1, order: [{ id: 'w-legacy', lastFocusedAt: 1, updatedAt: 1 }] }))
ls.setItem('corral.agentWindow.w-legacy', JSON.stringify({ v: 1, user: 101, winId: 'w-legacy', workspace: { v: 2, user: 101, groups: [] } }))
ls.setItem('corral.winXferAck.legacy-x', JSON.stringify({ t: 'win-xfer-ack', xferId: 'legacy-x' }))
ss.setItem('corral.agentWinId', 'w-legacy')
ss.setItem('corral.agentWindow', JSON.stringify({ v: 1, user: 101, winId: 'w-legacy' }))

// Plant another user's isolated data to confirm targeted cleanup does not wipe other accounts.
ls.setItem('corral.prefs.202', JSON.stringify({ customKeys: [{ label: 'b', keys: 'ls' }] }))
ls.setItem('corral.u.202.agentReadTitles.v1', JSON.stringify([['s-b', 'User B title']]))

// Write user 101 data through real modules.
agentsMod.persistAgentTitle('sess-101', '修复生产数据库权限问题')
agentsMod.ackBg('1|work|w1:p1', 1000)
paletteMod.noteRecentAgent('1|work|w1:p1', 2000)
accessHintMod.dismissPlainHintHost(7)
chimeMod.taken('s1:p1:done', 5000, ls)
storageMod.local.set('corral.agentTabs', JSON.stringify({ v: 2, user: 101, groups: [] }))
storageMod.local.set('corral.agentWindows', JSON.stringify({ v: 1, order: [{ id: 'w-101', lastFocusedAt: 10, updatedAt: 10 }] }))
storageMod.local.set('corral.agentWindow.w-101', JSON.stringify({ v: 1, user: 101, winId: 'w-101', workspace: { v: 2, user: 101, groups: [] }, savedAt: 10 }))
storageMod.local.set('corral.winXferAck.xf-101', JSON.stringify({ t: 'win-xfer-ack', xferId: 'xf-101', uid: 101, tabKey: '1||p1', targetWinId: 'w-2' }))
storageMod.local.set('corral.newAgentDirs', JSON.stringify(['/home/alice/secret-repo']))
storageMod.local.set('corral.sessOpen.s1', JSON.stringify({ kind: 'tmux', name: 'secret-mux' }))
storageMod.local.set('corral.lastOpen.7', JSON.stringify({ kind: 'herdr', name: 'work' }))
storageMod.local.set('corral.thought_translate_default_notice_dismissed', '1')
storageMod.keepNames('corral.convo.sideOpen', ['project:/home/alice/secret-repo'])
storageMod.session.set('corral.agentFront', 'tab-1')
storageMod.session.set('corral.agentViewState', JSON.stringify({ focusedGroupId: 'g-1', fronts: {} }))
storageMod.session.set('corral.agentWinId', 'w-101')
storageMod.session.set('corral.agentWindow', JSON.stringify({ v: 1, user: 101, winId: 'w-101', workspace: { v: 2, user: 101, groups: [] } }))

// Verify every user-data key was written under corral.u.101.*
assert.ok(ls.getItem('corral.u.101.agentReadTitles.v1')?.includes('修复生产数据库权限问题'))
assert.ok(ls.getItem('corral.u.101.bgAck')?.includes('1|work|w1:p1'))
assert.ok(ls.getItem('corral.u.101.recentAgents')?.includes('1|work|w1:p1'))
assert.equal(ls.getItem('corral.u.101.plainHintDismissed'), '[7]')
assert.equal(ls.getItem('corral.u.101.chime.s1:p1:done'), '5000')
assert.ok(ls.getItem('corral.u.101.agentTabs'))
assert.ok(ls.getItem('corral.u.101.agentWindows'))
assert.ok(ls.getItem('corral.u.101.agentWindow.w-101'))
assert.ok(ls.getItem('corral.u.101.winXferAck.xf-101'))
assert.ok(ls.getItem('corral.u.101.newAgentDirs')?.includes('secret-repo'))
assert.ok(ls.getItem('corral.u.101.sessOpen.s1')?.includes('secret-mux'))
assert.ok(ls.getItem('corral.u.101.lastOpen.7')?.includes('work'))
assert.equal(ls.getItem('corral.u.101.thought_translate_default_notice_dismissed'), '1')
assert.ok(ls.getItem('corral.u.101.convo.sideOpen')?.includes('secret-repo'))
assert.equal(ss.getItem('corral.u.101.agentFront'), 'tab-1')
assert.ok(ss.getItem('corral.u.101.agentViewState'))
assert.equal(ss.getItem('corral.u.101.agentWinId'), 'w-101')
assert.ok(ss.getItem('corral.u.101.agentWindow'))

// Verify User 202 cannot read User 101's scoped titles / tabs / windows / recent agents.
storageMod.setStorageUser(202)
assert.equal(agentsMod.readPersistedAgentTitle('sess-101'), undefined, 'user 202 must not see user 101 titles')
assert.equal(agentsMod.readPersistedAgentTitle('s-b'), 'User B title', 'user 202 sees own title')
assert.deepEqual(paletteMod.readRecentAgents(), {}, 'user 202 must not see user 101 recent agents')
assert.equal(storageMod.local.get('corral.agentTabs'), null, 'user 202 must not see user 101 tabs')
assert.equal(storageMod.local.get('corral.agentWindows'), null, 'user 202 must not see user 101 window registry')
assert.equal(storageMod.local.get('corral.agentWindow.w-101'), null, 'user 202 must not see user 101 window payload')
assert.equal(storageMod.local.get('corral.winXferAck.xf-101'), null, 'user 202 must not see user 101 transfer ack')
assert.equal(storageMod.session.get('corral.agentWinId'), null, 'user 202 must not see user 101 session winId')
assert.equal(storageMod.session.get('corral.agentWindow'), null, 'user 202 must not see user 101 session window')
assert.equal(storageMod.local.get('corral.thought_translate_default_notice_dismissed'), null, 'user 202 must not see user 101 translate notice dismissal')
assert.deepEqual(storageMod.keptNames('corral.convo.sideOpen'), [], 'user 202 must not see user 101 sidebar folds')

// 2. Logout cleanup for User 101 removes all User 101 keys + legacy unscoped keys + SW alerts cache,
//    while preserving pure UI preferences and other users' isolated keys.
storageMod.setStorageUser(101)
let clearListenerCalls = 0
const unsubClear = storageMod.onClearUserStorage(() => { clearListenerCalls++ })

await storageMod.clearUserStorage(101)
storageMod.setStorageUser(null)
agentsMod.forgetSessions()
accessHintMod.clearPlainHintMemory()
unsubClear()

assert.equal(clearListenerCalls, 1, 'onClearUserStorage listeners must fire on cleanup')
assert.deepEqual(deletedCaches, ['corral-alerts'], 'Service Worker alerts cache must be deleted on logout')

// User 101 scoped keys & legacy keys are all gone.
for (const k of [
  'corral.prefs.101',
  'corral.prefs.last',
  'corral.speech.orgNotice.101',
  'corral.u.101.agentReadTitles.v1',
  'corral.u.101.bgAck',
  'corral.u.101.recentAgents',
  'corral.u.101.plainHintDismissed',
  'corral.u.101.chime.s1:p1:done',
  'corral.u.101.agentTabs',
  'corral.u.101.agentWindows',
  'corral.u.101.agentWindow.w-101',
  'corral.u.101.winXferAck.xf-101',
  'corral.u.101.newAgentDirs',
  'corral.u.101.sessOpen.s1',
  'corral.u.101.lastOpen.7',
  'corral.u.101.thought_translate_default_notice_dismissed',
  'corral.u.101.convo.sideOpen',
  'corral.agentReadTitles.v1',
  'corral.bgAck',
  'corral.sessOpen.legacySess',
  'corral.lastOpen.9',
  'corral.chime.legacy',
  'corral.thought_translate_default_notice_dismissed',
  'corral.agentWindows',
  'corral.agentWindow.w-legacy',
  'corral.winXferAck.legacy-x',
]) {
  assert.equal(ls.getItem(k), null, `localStorage key ${k} must be cleared on logout`)
}

for (const k of [
  'corral.drafts',
  'corral.draft.legacy1',
  'corral.agentWinId',
  'corral.agentWindow',
  'corral.u.101.agentFront',
  'corral.u.101.agentViewState',
  'corral.u.101.agentWinId',
  'corral.u.101.agentWindow',
]) {
  assert.equal(ss.getItem(k), null, `sessionStorage key ${k} must be cleared on logout`)
}

// Pure UI preferences remain untouched.
assert.equal(ls.getItem('corral.theme'), 'dark')
assert.equal(ls.getItem('corral.lang'), 'zh-CN')
assert.equal(ls.getItem('corral.term.screenReader'), '1')
assert.ok(ls.getItem('corral.dock'))
assert.equal(ls.getItem('corral.convoSide'), '1')
assert.equal(ls.getItem('corral.hostOrder'), 'recent')
assert.equal(ss.getItem('corral.copyShortcutHintShown'), '1')
assert.equal(ss.getItem('corral.settingsY'), '240')

// Other user's isolated keys were not clobbered by User 101's logout.
assert.ok(ls.getItem('corral.prefs.202'))
assert.ok(ls.getItem('corral.u.202.agentReadTitles.v1'))

// 3. Passive session expiry / admin disable discovered on fresh reload (bootstrap returns user=null):
//    clearUserStorage(null) discovers the last signed-in user from corral.prefs.last and wipes their keys.
ls.setItem('corral.prefs.last', '202')
ls.setItem('corral.u.202.newAgentDirs', JSON.stringify(['/srv/private']))
await storageMod.clearUserStorage(null)
assert.equal(ls.getItem('corral.prefs.last'), null)
assert.equal(ls.getItem('corral.prefs.202'), null)
assert.equal(ls.getItem('corral.u.202.agentReadTitles.v1'), null)
assert.equal(ls.getItem('corral.u.202.newAgentDirs'), null)
assert.equal(ls.getItem('corral.theme'), 'dark', 'device theme still preserved after passive expiry cleanup')

// 3b. R1 P1-2: Cross-window sign-out when sibling Window A already cleared corral.prefs.last:
//     clearUserStorage(null) in Window B still purges ALL tab-local corral.u.* keys in sessionStorage!
ss.setItem('corral.u.101.agentWinId', 'w-sibling')
ss.setItem('corral.u.101.agentWindow', JSON.stringify({ v: 1, user: 101, winId: 'w-sibling', draftTabs: { 'draft:1': { promptText: 'secret' } } }))
ss.setItem('corral.settingsY', '300')
assert.equal(ls.getItem('corral.prefs.last'), null)
storageMod.setStorageUser(null)
await storageMod.clearUserStorage(null)
assert.equal(ss.getItem('corral.u.101.agentWinId'), null, 'R1 P1-2: unauthenticated clearUserStorage(null) purges sibling corral.u.* session keys even without prefs.last')
assert.equal(ss.getItem('corral.u.101.agentWindow'), null, 'R1 P1-2: unauthenticated clearUserStorage(null) purges sibling draft tabs in sessionStorage')
assert.equal(ss.getItem('corral.settingsY'), '300', 'device-level session pref preserved')

// 3c. R2 P1-2: Window B sitting on /login (curUid === null) receives AUTH_EVENT after Window A
//     signed in as User 42: clearTabUserSessionStorage() purges ONLY Window B's tab-local
//     sessionStorage while leaving User 42's shared localStorage (prefs.last, agentWindows) intact!
ls.setItem('corral.prefs.last', '42')
ls.setItem('corral.u.42.agentWindows', JSON.stringify({ v: 1, order: [{ id: 'w-42', lastFocusedAt: 1, updatedAt: 1 }] }))
ss.setItem('corral.u.101.agentWindow', JSON.stringify({ v: 1, user: 101, winId: 'w-stale' }))
ss.setItem('corral.drafts', JSON.stringify({ uid: 101, drafts: {} }))
ss.setItem('corral.settingsY', '310')
storageMod.clearTabUserSessionStorage()
assert.equal(ss.getItem('corral.u.101.agentWindow'), null, 'R2 P1-2: clearTabUserSessionStorage purges stale user sessionStorage')
assert.equal(ss.getItem('corral.drafts'), null, 'R2 P1-2: clearTabUserSessionStorage purges tab drafts')
assert.equal(ss.getItem('corral.settingsY'), '310', 'R2 P1-2: device-level session pref preserved')
assert.equal(ls.getItem('corral.prefs.last'), '42', 'R2 P1-2: shared localStorage prefs.last MUST NOT be touched')
assert.ok(ls.getItem('corral.u.42.agentWindows'), 'R2 P1-2: newly signed-in user 42 shared localStorage MUST NOT be wiped')
ls.removeItem('corral.prefs.last')
ls.removeItem('corral.u.42.agentWindows')

// 4. Wiring checks across app.tsx, Admin.tsx, connection.ts, and sw.js.
const appSrc = readSrc('../src/app.tsx')
assert.ok(appSrc.includes('clearUserStorage(prevUid)'), 'app.tsx clears user storage on sign-out and 401 unauthorized')
assert.ok(appSrc.includes('clearUserStorage(prevId)'), 'app.tsx clears previous user storage on account transition')
assert.ok(appSrc.includes('clearUserStorage(null)'), 'app.tsx clears stale user storage when bootstrap returns no user')
assert.ok(
  appSrc.includes('releaseAgentWindowOwnership()') && appSrc.includes('clearTabUserSessionStorage()'),
  'R2 P1-2: app.tsx AUTH_EVENT handler releases ownership and purges ONLY tab-local sessionStorage before reload',
)
assert.equal(
  appSrc.includes('clearUserStorage(curUid)'),
  false,
  'R2 P1-2: app.tsx AUTH_EVENT handler must NOT call clearUserStorage(curUid) which wipes newly signed-in user localStorage when curUid is null',
)
assert.ok(appSrc.includes('setStorageUser(b.user.id)'), 'app.tsx sets storage user scope on bootstrap')
assert.ok(appSrc.includes('await storageCleared'), 'app.tsx awaits SW cache deletion before SSO logout redirect')

const adminSrc = readSrc('../src/pages/Admin.tsx')
assert.ok(adminSrc.includes('clearUserStorage(u.id)'), 'Admin.tsx clears user storage on self logout-all')

const connSrc = readSrc('../src/terminal/connection.ts')
assert.ok(connSrc.includes('await clearUserStorage(null)'), 'connection.ts clears user storage before 401 redirect')

const swSrc = readSrc('../public/sw.js')
assert.ok(swSrc.includes("url.pathname.startsWith('/api/')"), 'sw.js never caches /api/ responses')
assert.ok(swSrc.includes('caches.delete(ALERTS)'), 'sw.js deletes ALERTS cache on account sign-out/switch')

console.log('logout-storage-cleanup: all tests passed')
