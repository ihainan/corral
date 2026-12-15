import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const sessionNameSrc = readFileSync(fileURLToPath(new URL('../src/terminal/sessionName.ts', import.meta.url)), 'utf8')
const endPolicySrc = readFileSync(fileURLToPath(new URL('../src/terminal/endSessionPolicy.ts', import.meta.url)), 'utf8')

const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText

const i18nStubUrl = `data:text/javascript;base64,${Buffer.from("export const t = (k) => k\n").toString('base64')}`
const snCode = transpile(sessionNameSrc).replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nStubUrl}'`)
const snUrl = `data:text/javascript;base64,${Buffer.from(snCode).toString('base64')}`
const endCode = transpile(endPolicySrc).replace(/from\s+['"]\.\/sessionName['"]/, `from '${snUrl}'`)
const {
  canEndRemoteSession,
  isDefaultHerdrSession,
  isNotConnectedEndError,
  knownRunningAgents,
  sessionClosePolicy,
  endRemoteSessionKeys,
  adminEndSessionToastKey,
  endSessionEndpoint,
  endSessionConfirmInfo,
} = await import(
  `data:text/javascript;base64,${Buffer.from(endCode).toString('base64')}`
)
const i18nSrc = readFileSync(fileURLToPath(new URL('../src/i18n.ts', import.meta.url)), 'utf8')

// 1. Plain SSH sessions cannot be ended separately; tmux and herdr can.
assert.equal(canEndRemoteSession({ persistence: 'tmux' }), true)
assert.equal(canEndRemoteSession({ persistence: 'herdr' }), true)
assert.equal(canEndRemoteSession({ persistence: 'none' }), false)
assert.equal(canEndRemoteSession({}), false)
assert.equal(canEndRemoteSession(null), false)

// 1b. Default herdr session detection and not_connected error helper.
assert.equal(isDefaultHerdrSession({ persistence: 'herdr', mux_session: '' }), true)
assert.equal(isDefaultHerdrSession({ persistence: 'herdr', mux_session: undefined }), true)
assert.equal(isDefaultHerdrSession({ persistence: 'herdr', mux_session: 'default' }), true)
assert.equal(isDefaultHerdrSession({ persistence: 'herdr', mux_session: 'work' }), false)
assert.equal(isDefaultHerdrSession({ persistence: 'tmux', mux_session: '' }), false)
assert.equal(isNotConnectedEndError({ code: 'not_connected' }), true)
assert.equal(isNotConnectedEndError({ code: 'end_failed' }), false)
assert.equal(isNotConnectedEndError(null), false)

// 2. Endpoint shape and encoding.
assert.deepEqual(endSessionEndpoint('abc123'), { method: 'POST', path: '/api/sessions/abc123/end' })
assert.deepEqual(endSessionEndpoint('a/b'), { method: 'POST', path: '/api/sessions/a%2Fb/end' })

// 3. Named herdr session with running agents: confirm info includes host, name, kind, deduplicated agent count.
const herdrWithAgents = {
  id: 's1',
  host_id: 1,
  host_name: 'host-a',
  state: 'running',
  created_at: 1,
  viewers: 1,
  cols: 80,
  rows: 24,
  title: '',
  persistence: 'herdr',
  mux_session: 'work',
  display_name: 'Acme Studio',
  meta: {
    t: 'herdr',
    workspaces: [
      { id: 'w1', name: 'main', agents: [{ pane_id: 'w1:p1', status: 'working' }, { pane_id: 'w1:p2', status: 'blocked' }] },
      { id: 'w2', name: 'aux', agents: [{ pane_id: 'w1:p1', status: 'working' }, { pane_id: 'w2:p1', status: 'idle' }] },
    ],
  },
}
assert.equal(knownRunningAgents(herdrWithAgents), 3)
assert.deepEqual(endSessionConfirmInfo(herdrWithAgents, [herdrWithAgents]), {
  host: 'host-a',
  name: 'Acme Studio (work)',
  kind: 'herdr',
  isDefaultHerdr: false,
  agents: 3,
  bodyKey: 'tabs.endSessionBodyAgents',
})

// 4. Default herdr session (mux_session === '' or 'default') uses dedicated wider-impact warning copy.
const herdrDefaultAgents = {
  ...herdrWithAgents,
  id: 's2a',
  mux_session: '',
  display_name: undefined,
}
assert.deepEqual(endSessionConfirmInfo(herdrDefaultAgents, [herdrDefaultAgents]), {
  host: 'host-a',
  name: 'newAgent.sessionDefault',
  kind: 'herdr',
  isDefaultHerdr: true,
  agents: 3,
  bodyKey: 'tabs.endSessionBodyHerdrDefaultAgents',
})

const herdrEmpty = {
  ...herdrWithAgents,
  id: 's2',
  mux_session: '',
  display_name: undefined,
  meta: { t: 'herdr', workspaces: [{ id: 'w1', name: 'main', agents: [] }] },
}
assert.equal(knownRunningAgents(herdrEmpty), 0)
assert.deepEqual(endSessionConfirmInfo(herdrEmpty, [herdrEmpty]), {
  host: 'host-a',
  name: 'newAgent.sessionDefault',
  kind: 'herdr',
  isDefaultHerdr: true,
  agents: 0,
  bodyKey: 'tabs.endSessionBodyHerdrDefaultNone',
})

const herdrDefaultLost = {
  ...herdrDefaultAgents,
  id: 's2b',
  mux_session: 'default',
  meta: { ...herdrWithAgents.meta, lost: true },
}
assert.deepEqual(endSessionConfirmInfo(herdrDefaultLost, [herdrDefaultLost]), {
  host: 'host-a',
  name: 'newAgent.sessionDefault',
  kind: 'herdr',
  isDefaultHerdr: true,
  agents: null,
  bodyKey: 'tabs.endSessionBodyHerdrDefaultUnknown',
})

// 5. Tmux session (no live agent summary) and lost named herdr session -> agents: null, unknown body key.
const tmuxSess = {
  id: 's3',
  host_id: 1,
  host_name: 'prod-1',
  state: 'running',
  created_at: 1,
  viewers: 1,
  cols: 80,
  rows: 24,
  title: '',
  persistence: 'tmux',
  mux_session: 'dev',
}
assert.equal(knownRunningAgents(tmuxSess), null)
assert.deepEqual(endSessionConfirmInfo(tmuxSess, [tmuxSess]), {
  host: 'prod-1',
  name: 'dev',
  kind: 'tmux',
  isDefaultHerdr: false,
  agents: null,
  bodyKey: 'tabs.endSessionBodyUnknown',
})

const herdrLost = { ...herdrWithAgents, meta: { ...herdrWithAgents.meta, lost: true } }
assert.equal(knownRunningAgents(herdrLost), null)
assert.equal(endSessionConfirmInfo(herdrLost, [herdrLost]).bodyKey, 'tabs.endSessionBodyUnknown')

// 6. Verify zh/en i18n copy for default herdr session warning, not_connected, and close-tab-only fallback.
for (const key of [
  'error.not_connected',
  'tabs.closeTabOnly',
  'tabs.endSessionBodyHerdrDefaultAgents',
  'tabs.endSessionBodyHerdrDefaultNone',
  'tabs.endSessionBodyHerdrDefaultUnknown',
]) {
  const matches = i18nSrc.match(new RegExp(`'${key.replaceAll('.', '\\.')}'`, 'g')) ?? []
  assert.equal(matches.length, 2, `expected both zh and en entries for ${key}`)
}
assert.ok(i18nSrc.includes('herdr 默认会话，其中所有工作区和智能体都会退出'), 'zh default herdr copy')
assert.ok(i18nSrc.includes('default herdr session'), 'en default herdr copy')
assert.ok(i18nSrc.includes('和主机的连接已断开，无法结束主机上的会话。'), 'zh not_connected copy')

// 7. Disconnect vs end session policy (003) and dispatched toast key (060).
assert.deepEqual(sessionClosePolicy({ persistence: 'tmux' }), {
  disconnectOnly: true,
  danger: false,
  actionKey: 'term.disconnect',
  titleKey: 'term.disconnectNamed',
  bodyKey: 'term.disconnectConfirmTmux',
})
assert.deepEqual(sessionClosePolicy({ persistence: 'herdr' }), {
  disconnectOnly: true,
  danger: false,
  actionKey: 'term.disconnect',
  titleKey: 'term.disconnectNamed',
  bodyKey: 'term.disconnectConfirmHerdr',
})
assert.deepEqual(sessionClosePolicy({ persistence: 'none' }), {
  disconnectOnly: false,
  danger: true,
  actionKey: 'term.closeSession',
  titleKey: 'hosts.closeSessionOf',
  bodyKey: 'term.closePlainConfirm',
})
assert.equal(endRemoteSessionKeys('tmux').menuKey, 'tabs.menu.endTmux')
assert.equal(endRemoteSessionKeys('herdr').menuKey, 'tabs.menu.stopHerdr')
assert.equal(adminEndSessionToastKey('dispatched'), 'admin.sessions.endDispatched')
assert.equal(adminEndSessionToastKey('ended'), 'admin.sessions.endDone')
assert.equal(adminEndSessionToastKey(undefined), 'admin.sessions.endDone')

console.log('end session policy tests: ok')
