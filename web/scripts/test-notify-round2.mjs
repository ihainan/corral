// Round 2 regression tests covering Codex review1 findings:
// P1-1 (Terminal same-ID reconnect after clean gateway restart + browser E2E),
// P1-2 (tmux server identity disambiguation + ambiguity fail-closed + alert dedup),
// P2-5 (TerminalTabs keepTabs instance change without ID change),
// P2-7 (tmux pane moved to another session on same server vs different server),
// P2-8 (storage event from another window must not clobber explicit deep link),
// P3-9 (tmux whitespace-only/leading/trailing & >120-char session names),
// P3-10 (Peer link normal click preserves full stable identity).

import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync } from 'node:fs'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createHash } from 'node:crypto'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget } from './cdp-target.mjs'
import { appDist } from './app-dist.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

const transpile = (code, jsx = false) =>
  ts.transpileModule(code, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.ReactJSX } : {}),
    },
  }).outputText

const toDataUrl = (js) => `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
const readSrc = (rel) => readFileSync(resolve(here, rel), 'utf8')

const failures = []
async function check(name, fn) {
  try {
    await fn()
    console.log(`PASS: ${name}`)
  } catch (err) {
    failures.push({ name, err })
    console.error(`FAIL: ${name}\n  ${err?.message || err}`)
  }
}

async function runUnitRepros() {
  const i18nStub = toDataUrl(`export const t = (k) => k\n`)
  const sessionNameUrl = toDataUrl(
    transpile(readSrc('../src/terminal/sessionName.ts')).replace(/from\s+['"]\.\.\/i18n['"]/, `from '${i18nStub}'`),
  )
  const peerSenderUrl = toDataUrl(transpile(readSrc('../src/terminal/peerSender.ts')))

  const sn = await import(sessionNameUrl)
  const ps = await import(peerSenderUrl)

  // --- P1-2 + P3-9: tmux server identity & whitespace preservation ---
  await check('P1-2 + P3-9: buildAgentAddress/parseStableSessionIdentity carry tmux server identity and preserve whitespace', async () => {
    const sess = {
      id: 'aaaa1111aaaa1111aaaa1111aaaa1111',
      host_id: 12,
      persistence: 'tmux',
      mux_session: ' work ',
      tmux_session_id: '$4',
      tmux_socket: 'alt',
      meta: { t: 'tmux', session_id: '$4', server_pid: '4242', socket_path: '/tmp/tmux-1000/alt' },
    }
    const url = sn.buildAgentAddress({ s: sess.id, pane: '%3', session: sess })
    const q = new URL(url, 'https://corral.local').searchParams
    assert.equal(q.get('mux_session'), ' work ', 'tmux leading/trailing spaces must not be trimmed')
    assert.equal(q.get('tmux_sock'), '/tmp/tmux-1000/alt', 'tmux_sock must be included')
    assert.equal(q.get('tmux_pid'), '4242', 'tmux_pid must be included')
    assert.equal(q.get('tmux_sid'), '$4', 'tmux_sid must be included')

    const parsed = sn.parseStableSessionIdentity(q)
    assert.equal(parsed?.muxSession, ' work ')
    assert.equal(parsed?.tmuxSock, '/tmp/tmux-1000/alt')
    assert.equal(parsed?.tmuxPid, '4242')
    assert.equal(parsed?.tmuxSid, '$4')

    // Whitespace-only tmux session name is valid in tmux
    assert.equal(sn.normalizeMuxSessionName('tmux', ' '), ' ')
    const wsParsed = sn.parseStableSessionIdentity(new URLSearchParams('host=12&mux=tmux&mux_session=+'))
    assert.equal(wsParsed?.muxSession, ' ')

    // Long (>120 char, <=256 byte) tmux session name preserved in peerSender
    const longName = ' ' + 'a'.repeat(180) + ' '
    const resolved = ps.resolvePeerSender({
      from: 'uds:/tmp/x.sock',
      peerPid: 100,
      peerStart: 200,
      peers: {
        '100:200': {
          session_id: 'sess-long',
          pane: '%5',
          title: 'worker',
          host_id: 12,
          persistence: 'tmux',
          mux_session: longName,
          tmux_socket: '/tmp/tmux-1000/alt',
          tmux_server_pid: '4242',
          tmux_session_id: '$4',
        },
      },
    })
    assert.equal(resolved.kind, 'live')
    const pq = new URL(resolved.href, 'https://corral.local').searchParams
    assert.equal(pq.get('mux_session'), longName, 'peerHref must keep full 182-char tmux name with spaces')
    assert.equal(pq.get('tmux_sock'), '/tmp/tmux-1000/alt')
    assert.equal(pq.get('tmux_pid'), '4242')
    assert.equal(pq.get('tmux_sid'), '$4')
  })

  // --- P1-2: Two tmux servers with same session name "dev" ---
  await check('P1-2: resolveAgentDeepLink disambiguates two tmux servers and fails closed on ambiguity', async () => {
    assert.equal(typeof sn.resolveAgentDeepLink, 'function', 'resolveAgentDeepLink must be exported')
    const s1 = {
      id: '11111111111111111111111111111111',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$0', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', panes: [{ id: '%1' }] },
    }
    const s2 = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: 'alt',
      meta: { t: 'tmux', session_id: '$0', server_pid: '2002', socket_path: '/tmp/tmux-1000/alt', panes: [{ id: '%1' }] },
    }
    const entries = [
      { key: sn.agentKey(s1, '%1'), session: s1, pane: '%1' },
      { key: sn.agentKey(s2, '%1'), session: s2, pane: '%1' },
    ]

    // With full server identity for s2, stale session ID resolves strictly to s2 (not s1!).
    const pickS2 = {
      s: 'old00000000000000000000000000000',
      pane: '%1',
      explicit: true,
      stable: { host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: '/tmp/tmux-1000/alt', tmuxPid: '2002', tmuxSid: '$0' },
    }
    const hit2 = sn.resolveAgentDeepLink(entries, [s1, s2], pickS2)
    assert.equal(hit2?.session.id, s2.id, 'must pick s2 by tmux server identity')

    // Legacy link without tmuxSock/tmuxPid when two servers share "dev" + "%1": AMBIGUOUS -> must return undefined (fail closed)!
    const pickAmbig = {
      s: 'old00000000000000000000000000000',
      pane: '%1',
      explicit: true,
      stable: { host: 5, mux: 'tmux', muxSession: 'dev' },
    }
    const hitAmbig = sn.resolveAgentDeepLink(entries, [s1, s2], pickAmbig)
    assert.equal(hitAmbig, undefined, 'ambiguous tmux link without server identity must not guess s1')

    // sameStableSessionIdentity distinguishes two tmux servers with same session name
    assert.equal(
      sn.sameStableSessionIdentity(
        { host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: '/tmp/tmux-1000/default', tmuxPid: '1001' },
        { host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: '/tmp/tmux-1000/alt', tmuxPid: '2002' },
      ),
      false,
    )
  })

  // --- P1-2: InPageAlerts dedup & resolveAlertAgentTitle across two tmux servers ---
  await check('P1-2: InPageAlerts does not dedupe two tmux servers and resolveAlertAgentTitle fails closed on ambiguity', async () => {
    // Call real isSameAlertTarget from InPageAlerts.tsx (behaviorally verify tmux server disambiguation)
    const alertsSrc = readSrc('../src/components/InPageAlerts.tsx')
    const alertsAst = ts.createSourceFile('InPageAlerts.tsx', alertsSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    const isSameFn = alertsAst.statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === 'isSameAlertTarget')
    assert.ok(isSameFn, 'expected exported isSameAlertTarget in InPageAlerts.tsx')
    const isSameAlertTarget = new Function(
      'env',
      `with (env) {\n${transpile(isSameFn.getText(alertsAst).replace(/^export\s+/, ''))}\nreturn isSameAlertTarget\n}`,
    )({
      parseStableSessionIdentity: sn.parseStableSessionIdentity,
      sameStableSessionIdentity: sn.sameStableSessionIdentity,
    })
    assert.equal(
      isSameAlertTarget(
        'https://corral.local/agents?s=1111&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Fdefault&tmux_pid=1001',
        '/agents?s=2222&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Falt&tmux_pid=2002',
      ),
      false,
      'InPageAlerts must not dedupe alerts from two different tmux servers',
    )
    assert.equal(
      isSameAlertTarget(
        'https://corral.local/agents?s=1111&pane=%251&host=5&mux=tmux&mux_session=dev',
        '/agents?s=2222&pane=%251&host=5&mux=tmux&mux_session=dev',
      ),
      false,
      'InPageAlerts must not dedupe legacy tmux alerts without server identity across different session IDs',
    )
    assert.equal(
      isSameAlertTarget(
        'https://corral.local/agents?s=1111&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Falt&tmux_pid=2002',
        '/agents?s=2222&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Falt&tmux_pid=2002',
      ),
      true,
      'InPageAlerts should dedupe alerts targeting the exact same tmux server + session + pane',
    )

    const apiStub = toDataUrl(`export const api = async () => []; export const authGen = () => 1; export const onAuthChange = () => () => {}\n`)
    const loadRetryStub = toDataUrl(`export const bindLoadRetryBrowserEvents = () => () => {}; export const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); export const isRetryableBootError = () => false\n`)
    const prefsStub = toDataUrl(`export const getPrefs = () => ({ notifySubagents: 'needs' }); export const usePrefs = getPrefs\n`)
    const pushStub = toDataUrl(
      `export const isPushConnected = () => false; export const isPushHostCovered = () => false; export const onPushAgents = () => () => {}; export const onPushStateChange = () => () => {}; export const watchPushHosts = () => () => {}\n`,
    )
    const pushLogicStub = toDataUrl(
      `export const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; export const agentsNextPollDelay = () => 3000; export const allVisibleHostsCovered = () => false; export const createAgentsHintCoalescer = () => ({ bump: () => {}, clear: () => {}, trigger() {}, cancel() {} }); export const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); export const markSessionsDirty = (s) => s; export const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); export const succeedSessionsRead = (s) => s; export const failSessionsRead = (s) => s; export const isSessionsListCurrent = () => false; export const needsSessionsCatchUp = () => false\n`,
    )
    const askScreenStub = toDataUrl(`export const readAskScreen = () => null\n`)
    const menuStub = toDataUrl(`export const asksQuestion = () => false; export const choices = () => []; export const codexAsk = () => null; export const devinAsk = () => null; export const promptBlock = () => null; export const question = () => ''\n`)
    const sideStateUrl = toDataUrl(transpile(readSrc('../src/terminal/sideState.ts')))
    const tmuxRowUrl = toDataUrl(
      transpile(readSrc('../src/terminal/tmuxRow.ts'))
        .replace(/from\s+['"]\.\/askScreen['"]/, `from '${askScreenStub}'`)
        .replace(/from\s+['"]\.\/menu['"]/, `from '${menuStub}'`),
    )
    const agentsUrl = toDataUrl(
      transpile(readSrc('../src/terminal/agents.ts'))
        .replace(/from\s+['"]react['"]/, `from '${toDataUrl('export const useEffect = () => {}; export const useState = (x) => [typeof x === "function" ? x() : x, () => {}]\n')}'`)
        .replace(/from\s+['"]\.\.\/api['"]/, `from '${apiStub}'`)
        .replace(/from\s+['"]\.\.\/loadRetry['"]/, `from '${loadRetryStub}'`)
        .replace(/from\s+['"]\.\.\/prefs['"]/, `from '${prefsStub}'`)
        .replace(/from\s+['"]\.\/pushEvents['"]/, `from '${pushStub}'`)
        .replace(/from\s+['"]\.\/pushEventsLogic['"]/, `from '${pushLogicStub}'`)
        .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
        .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
        .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`),
    )
    const ag = await import(agentsUrl)
    ag.noteSessions([
      {
        id: '11111111111111111111111111111111',
        host_id: 5,
        host_name: 'box',
        state: 'running',
        created_at: 1,
        viewers: 0,
        cols: 80,
        rows: 24,
        title: '',
        recording: false,
        persistence: 'tmux',
        mux_session: 'dev',
        tmux_session_id: '$0',
        tmux_socket: '',
        meta: {
          t: 'tmux',
          session: 'dev',
          session_id: '$0',
          server_pid: '1001',
          socket_path: '/tmp/tmux-1000/default',
          waiting: 1,
          workspaces: [{ id: 'w0', label: '0', agents: [{ pane_id: '%1', label: 'ServerOneAgent', agent: 'claude', status: 'blocked', title: 'ServerOneAgent' }] }],
        },
      },
      {
        id: '22222222222222222222222222222222',
        host_id: 5,
        host_name: 'box',
        state: 'running',
        created_at: 2,
        viewers: 0,
        cols: 80,
        rows: 24,
        title: '',
        recording: false,
        persistence: 'tmux',
        mux_session: 'dev',
        tmux_session_id: '$0',
        tmux_socket: 'alt',
        meta: {
          t: 'tmux',
          session: 'dev',
          session_id: '$0',
          server_pid: '2002',
          socket_path: '/tmp/tmux-1000/alt',
          waiting: 1,
          workspaces: [{ id: 'w0', label: '0', agents: [{ pane_id: '%1', label: 'ServerTwoAgent', agent: 'claude', status: 'blocked', title: 'ServerTwoAgent' }] }],
        },
      },
    ])
    // With tmux_sock/tmux_pid targeting server 2, resolves ServerTwoAgent.
    const title2 = ag.resolveAlertAgentTitle(
      '/agents?s=old0000&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Falt&tmux_pid=2002&tmux_sid=%240',
    )
    assert.equal(title2, 'ServerTwoAgent')
    // Without tmux server identity, ambiguous -> must return undefined (not guess ServerOneAgent).
    const titleAmbig = ag.resolveAlertAgentTitle('/agents?s=old0000&pane=%251&host=5&mux=tmux&mux_session=dev')
    assert.equal(titleAmbig, undefined, 'ambiguous alert URL must not guess ServerOneAgent')
  })

  // --- P2-7: Pane moved to another tmux session on the SAME server vs DIFFERENT server ---
  await check('P2-7: resolveAgentDeepLink finds tmux pane moved on same server, rejects different server', async () => {
    assert.equal(typeof sn.resolveAgentDeepLink, 'function', 'resolveAgentDeepLink must be exported')
    const sDev = {
      id: '11111111111111111111111111111111',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$0', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', panes: [{ id: '%9' }] },
    }
    const sOpsSameSrv = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'ops',
      tmux_session_id: '$1',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$1', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', panes: [{ id: '%3' }] },
    }
    const sOtherSrv = {
      id: '33333333333333333333333333333333',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'ops',
      tmux_session_id: '$1',
      tmux_socket: 'other',
      meta: { t: 'tmux', session_id: '$1', server_pid: '9999', socket_path: '/tmp/tmux-1000/other', panes: [{ id: '%3' }] },
    }

    // Pane %3 moved from dev ($0) to ops ($1) on the SAME server (1001, default socket).
    // Even with s === sDev.id (preserved ID!), sDev no longer has %3 -> must find %3 in sOpsSameSrv!
    const entriesSame = [
      { key: sn.agentKey(sDev, '%9'), session: sDev, pane: '%9' },
      { key: sn.agentKey(sOpsSameSrv, '%3'), session: sOpsSameSrv, pane: '%3' },
    ]
    const pickMoved = {
      s: sDev.id,
      pane: '%3',
      explicit: true,
      stable: { host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: '/tmp/tmux-1000/default', tmuxPid: '1001', tmuxSid: '$0' },
    }
    const hitMoved = sn.resolveAgentDeepLink(entriesSame, [sDev, sOpsSameSrv], pickMoved)
    assert.equal(hitMoved?.session.id, sOpsSameSrv.id, 'moved pane on same tmux server must be found')
    assert.equal(hitMoved?.pane, '%3')

    // Pane %3 only exists on a DIFFERENT tmux server (9999, /tmp/tmux-1000/other): must NOT cross servers!
    const entriesDiff = [
      { key: sn.agentKey(sDev, '%9'), session: sDev, pane: '%9' },
      { key: sn.agentKey(sOtherSrv, '%3'), session: sOtherSrv, pane: '%3' },
    ]
    const hitDiff = sn.resolveAgentDeepLink(entriesDiff, [sDev, sOtherSrv], pickMoved)
    assert.equal(hitDiff, undefined, 'must not match pane %3 on a different tmux server')
  })

  // --- P2-3 + P1-1 (REAL TermConnection): reopen() + epoch mismatch drops queued input ---
  await check('P1-1 + P2-3 + P2-4: TermConnection reopen() and epoch change discards queued input even with matching byte length', async () => {
    const leaveStub = toDataUrl(`export const allowLeave = () => {}; export const isActiveTerminalStatus = () => true; export const setLeaveGuardTerminal = () => {}\n`)
    const storageStub = toDataUrl(`export const clearUserStorage = () => {}; export const setStorageUser = () => {}\n`)
    const connUrl = toDataUrl(
      transpile(readSrc('../src/terminal/connection.ts'))
        .replace(/from\s+['"]\.\.\/leaveGuard['"]/, `from '${leaveStub}'`)
        .replace(/from\s+['"]\.\.\/storage['"]/, `from '${storageStub}'`),
    )
    const sockets = []
    class FakeWS {
      static CONNECTING = 0
      static OPEN = 1
      static CLOSING = 2
      static CLOSED = 3
      constructor(url) {
        this.url = url
        this.readyState = FakeWS.OPEN
        this.sent = []
        sockets.push(this)
      }
      send(data) {
        this.sent.push(data)
      }
      close() {
        this.readyState = FakeWS.CLOSED
      }
      emitText(obj) {
        this.onmessage?.({ data: JSON.stringify(obj) })
      }
      emitBinary(offset, str) {
        const bytes = Buffer.from(str, 'utf8')
        const buf = Buffer.alloc(8 + bytes.length)
        buf.writeBigUInt64BE(BigInt(offset), 0)
        bytes.copy(buf, 8)
        this.onmessage?.({ data: buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) })
      }
      emitClose(code = 1006) {
        this.readyState = FakeWS.CLOSED
        this.onclose?.({ code })
      }
    }
    const prevGlobals = {
      WebSocket: globalThis.WebSocket,
      window: globalThis.window,
      document: globalThis.document,
      location: globalThis.location,
    }
    const prevNavigatorDesc = Object.getOwnPropertyDescriptor(globalThis, 'navigator')
    globalThis.WebSocket = FakeWS
    const timers = []
    globalThis.window = {
      addEventListener() {},
      removeEventListener() {},
      setTimeout: (fn) => {
        timers.push(fn)
        return timers.length
      },
      clearTimeout() {},
      setInterval: () => 1,
      clearInterval() {},
    }
    globalThis.document = {
      visibilityState: 'visible',
      addEventListener() {},
      removeEventListener() {},
    }
    globalThis.location = { protocol: 'http:', host: '127.0.0.1' }
    Object.defineProperty(globalThis, 'navigator', { value: { onLine: true }, configurable: true })
    try {
      const { TermConnection } = await import(connUrl)
      const resets = []
      const rejected = []
      let ended = null
      const conn = new TermConnection('aaaa1111aaaa1111aaaa1111aaaa1111', {
        onReset: (modes) => {
          resets.push(modes)
          return true
        },
        onData: () => true,
        onStatus: () => {},
        onEnd: (e) => {
          ended = e
        },
        onInputRejected: (reason) => rejected.push(reason),
      })
      const ws1 = sockets[0]
      ws1.emitText({ t: 'hello', reset: true, offset: 0, epoch: 'epoch-1', conn_gen: 1, state: 'running', pane_target: 'tmux:1:s:$0:%1' })
      ws1.emitBinary(0, 'old123')
      ws1.emitText({ t: 'live', pane_target: 'tmux:1:s:$0:%1' })

      // Drop socket abruptly and queue input while disconnected at offset=6, conn_gen=1.
      ws1.emitClose(1006)
      assert.equal(conn.send('rm -rf /\n'), 'queued')

      // Fire the scheduled reconnect timer -> opens WS #2 with a NEW epoch ('epoch-2'),
      // same conn_gen=1, same pane_target, and DIFFERENT 6-byte output ('new456') so offset ends at 6 again.
      const reconnectFn = timers.pop()
      assert.equal(typeof reconnectFn, 'function', 'expected scheduleReconnect timer')
      reconnectFn()
      const ws2 = sockets[1]
      assert.ok(ws2.url.includes('offset=6') && ws2.url.includes('epoch=epoch-1'), `WS #2 should carry offset+epoch, got ${ws2.url}`)
      ws2.emitText({ t: 'hello', reset: true, offset: 0, epoch: 'epoch-2', conn_gen: 1, state: 'running', pane_target: 'tmux:1:s:$0:%1' })
      ws2.emitBinary(0, 'new456')
      ws2.emitText({ t: 'live', pane_target: 'tmux:1:s:$0:%1' })

      const sentQueued = ws2.sent.filter((x) => typeof x !== 'string' || x.includes('queued_input'))
      assert.equal(sentQueued.length, 0, `P2-3: queued input from old epoch must NOT be sent after epoch change, sent=${JSON.stringify(ws2.sent)}`)
      assert.ok(rejected.length >= 1, 'P2-3: expected onInputRejected when discarding stale-epoch queued input')

      // Clean shutdown followed by reopen(): WS #3 must open without stale offset/epoch.
      ws2.emitText({ t: 'state', state: 'closed', reason: 'server shutting down' })
      assert.equal(ended?.reason, 'server shutting down')
      conn.reopen()
      const ws3 = sockets[2]
      assert.ok(ws3, 'P1-1: reopen() must open a new WebSocket')
      assert.ok(!ws3.url.includes('offset=') && !ws3.url.includes('epoch='), `reopen() WS #3 must reset offset/epoch, got ${ws3.url}`)
      conn.dispose()
    } finally {
      Object.assign(globalThis, prevGlobals)
      if (prevNavigatorDesc) Object.defineProperty(globalThis, 'navigator', prevNavigatorDesc)
      else delete globalThis.navigator
    }
  })

  // --- P2-2 (REAL TerminalTabs keepTabs + load): deploy with preserved IDs + first manual close ---
  await check('P2-2: TerminalTabs keepTabs uses X-Corral-Instance from GET /api/sessions and does not reopen first manually closed tab', async () => {
    const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
    const tabsAst = ts.createSourceFile('TerminalTabs.tsx', tabsSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    const compFn = tabsAst.statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === 'TerminalTabs')
    assert.ok(compFn && compFn.body)
    const findVarInit = (stmts, name) => {
      for (const st of stmts) {
        if (!ts.isVariableStatement(st)) continue
        for (const d of st.declarationList.declarations) {
          if (ts.isIdentifier(d.name) && d.name.text === name && d.initializer) return d.initializer.getText(tabsAst)
        }
      }
      return null
    }
    const applyFeedInit = findVarInit(compFn.body.statements, 'applyFeed')
    const keepTabsInit = findVarInit(compFn.body.statements, 'keepTabs')
    assert.ok(applyFeedInit && keepTabsInit, 'expected applyFeed and keepTabs in TerminalTabs.tsx')
    const js = transpile(`const applyFeed = ${applyFeedInit}\nconst keepTabs = ${keepTabsInit}`)

    const S1 = { id: 'aaaa1111aaaa1111aaaa1111aaaa1111', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work' }
    let serverInst = 'inst-1'
    let serverList = [S1]
    let keptStore = null
    const postCalls = []
    let keepPromise = Promise.resolve()
    let feedSeq = 0

    const env = {
      useCallback: (fn) => fn,
      sessionsLoadedRef: { current: false },
      instanceRef: { current: null },
      userRef: { current: undefined },
      userGen: { current: -1 },
      reopening: { current: false },
      leftRef: { current: false },
      pendingKeepTabsRef: { current: null },
      mountedReqIdRef: { current: 0 },
      endedAt: { current: new Map() },
      loadRef: { current: () => {} },
      authGen: () => 1,
      isActiveSessionState: (st) => st === 'running' || st === 'reconnecting',
      isExplicitlyClosedSession: () => false,
      inPlace: (x) => x,
      markRead: () => {},
      setSessions: () => {},
      setInitialError: () => {},
      setListAt: () => {},
      errorText: (e) => String(e),
      readKept: () => keptStore,
      writeKept: (v) => {
        keptStore = v
      },
      keptOpen: (k, running) => running.some((s) => s.host_id === k.host_id && s.mux_session === k.open.name),
      choiceOf: (s) => ({ kind: s.persistence, name: s.mux_session }),
      estimateSize: () => ({ cols: 80, rows: 24 }),
      KEPT_FRESH: 3600_000,
      toast: () => {},
      t: (k) => k,
      probeBootstrap: async () => ({ instance: serverInst, user: { id: 1 } }),
      api: async (method, path, body, opts) => {
        if (method === 'GET' && path === '/api/sessions') {
          opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Instance': serverInst }) })
          return serverList
        }
        if (method === 'POST' && path === '/api/sessions') {
          postCalls.push(body)
          return S1
        }
        return {}
      },
    }
    const { applyFeed, keepTabs } = new Function('env', `with (env) {\n${js}\nreturn { applyFeed, keepTabs }\n}`)(env)
    const poll = () => {
      const fetchedAt = Date.now()
      let inst = null
      void env.api('GET', '/api/sessions', undefined, {
        onResponse: (r) => {
          inst = r.headers.get('X-Corral-Instance')
        },
      }).then((raw) => {
        feedSeq++
        applyFeed({
          raw,
          sessions: raw,
          failed: false,
          error: null,
          fetchedAt,
          readAtGw: 1000,
          instance: inst,
          signedIn: env.authGen(),
          seq: feedSeq,
        })
      })
    }
    env.loadRef.current = () => poll()
    const runPoll = async () => {
      poll()
      await new Promise((r) => setTimeout(r, 60))
      await keepPromise
    }
    // Poll 1: initial run on inst-1 with S1 running.
    await runPoll()
    assert.equal(keptStore?.instance, 'inst-1')
    assert.equal(keptStore?.tabs?.length, 1)

    // Gateway deploys -> inst-2, and S1 restored with the EXACT SAME ID before Poll 2.
    serverInst = 'inst-2'
    serverList = [S1]
    await runPoll()
    assert.equal(keptStore?.instance, 'inst-2', 'P2-2: Poll 2 must refresh kept.instance to inst-2 even though S1 ID did not change')

    // User manually closes S1 on inst-2 -> Poll 3 sees empty list.
    serverList = []
    await runPoll()
    assert.equal(postCalls.length, 0, `P2-2: manually closed tab after deploy must NOT be reopened, got POST calls: ${JSON.stringify(postCalls)}`)
    assert.ok(typeof keepTabs === 'function')
  })

  // --- P2-7 (Round 3 #7): no-pane link across two empty tmux servers on same host ---
  await check('P2-7 (no-pane): tmuxKey and resolveAgentDeepLink distinguish two empty tmux servers with same session name', async () => {
    const prefsStub = toDataUrl(`export const setChromeColor = () => {}\n`)
    const chatSendUrl = toDataUrl(
      transpile(readSrc('../src/terminal/chatSend.ts')).replace(/from\s+['"]\.\.\/prefs['"]/, `from '${prefsStub}'`),
    )
    const { tmuxKey } = await import(chatSendUrl)
    const s1 = {
      id: '11111111111111111111111111111111',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$0', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', workspaces: [] },
    }
    const s2 = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: 'alt',
      meta: { t: 'tmux', session_id: '$0', server_pid: '2002', socket_path: '/tmp/tmux-1000/alt', workspaces: [] },
    }
    assert.notEqual(tmuxKey(s1), tmuxKey(s2), 'P2-7: tmuxKey must distinguish two tmux servers with same session name')
    // Deduplicate like AgentsChat.tsx others loop:
    const seen = new Set()
    const entries = []
    for (const s of [s1, s2]) {
      if (seen.has(tmuxKey(s))) continue
      seen.add(tmuxKey(s))
      entries.push({ key: tmuxKey(s), s })
    }
    assert.equal(entries.length, 2, 'both empty tmux servers must remain separate entries')
    const hit = sn.resolveAgentDeepLink(
      entries,
      [s1, s2],
      {
        s: 'old00000000000000000000000000000',
        stable: { host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: '/tmp/tmux-1000/alt', tmuxPid: '2002', tmuxSid: '$0' },
      },
      { tmuxKey },
    )
    assert.equal(hit?.s.id, s2.id, 'P2-7: no-pane deep link targeting PID 2002 must return s2, not s1')
  })

  // --- P2-8 (Round 3 #8): moved tmux pane vs historical exited row on original session ---
  await check('P2-8 (moved pane + exited row): resolveAgentDeepLink prefers live moved pane on same tmux server over historical exited row', async () => {
    const sDev = {
      id: '11111111111111111111111111111111',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$0', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', workspaces: [] },
    }
    const sOps = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'ops',
      tmux_session_id: '$1',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$1', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', workspaces: [] },
    }
    const entries = [
      { key: `exited-row|${sn.agentKey(sDev, '%1')}|inst_old`, s: sDev, pane: '%1', row: { a: { exited: true, instance_id: 'inst_old' } } },
      { key: sn.agentKey(sOps, '%1'), s: sOps, pane: '%1', row: { a: { exited: false } } },
    ]
    const stable = { host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: '/tmp/tmux-1000/default', tmuxPid: '1001', tmuxSid: '$0' }
    // Case A: original session ID still valid.
    const hitDirect = sn.resolveAgentDeepLink(entries, [sDev, sOps], { s: sDev.id, pane: '%1', stable }, { exitedAgentsOn: true })
    assert.equal(hitDirect?.s.id, sOps.id, 'Case A (direct ID): must select live moved pane in ops, not historical exited row in dev')
    assert.equal(hitDirect?.row?.a?.exited, false)
    // Case B: original session ID stale (fallback via stable identity).
    const hitStale = sn.resolveAgentDeepLink(entries, [sDev, sOps], { s: 'stale-old-id', pane: '%1', stable }, { exitedAgentsOn: true })
    assert.equal(hitStale?.s.id, sOps.id, 'Case B (stale ID): must select live moved pane in ops, not historical exited row in dev')
    assert.equal(hitStale?.row?.a?.exited, false)
  })

  // --- P2-9: tmux peer link targets exact sender pane even when focus moved ---
  await check('P2-9: tmux peer link includes sender pane and does not follow changed focused_pane', async () => {
    const sDev = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$0', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', focused_pane: '%2', workspaces: [] },
    }
    const resolved = ps.resolvePeerSender({
      from: 'uds:/tmp/p.sock',
      peerPid: 100,
      peerStart: 200,
      peers: {
        '100:200': {
          session_id: 'old-session-id',
          pane: '%1',
          title: 'sender-agent',
          host_id: 5,
          persistence: 'tmux',
          mux_session: 'dev',
          tmux_socket: '/tmp/tmux-1000/default',
          tmux_server_pid: '1001',
          tmux_session_id: '$0',
        },
      },
    })
    assert.equal(resolved.kind, 'live')
    const q = new URL(resolved.href, 'https://corral.local').searchParams
    assert.equal(q.get('pane'), '%1')
    const entries = [
      { key: sn.agentKey(sDev, '%1'), s: sDev, pane: '%1' },
      { key: sn.agentKey(sDev, '%2'), s: sDev, pane: '%2' },
    ]
    const hit = sn.resolveAgentDeepLink(entries, [sDev], {
      s: resolved.sessionId,
      pane: resolved.pane,
      stable: sn.parseStableSessionIdentity(q),
    })
    assert.equal(hit?.pane, '%1', 'P2-9: must open sender pane %1, not currently focused pane %2')
  })

  // --- Round 2 #8 (REAL fromOther) + P3-10 (REAL openPeer) + P3-12 (REAL follow equality) ---
  await check('P2-8 (storage) + P3-10 (openPeer) + P3-12 (follow pick equality): behavioral checks on real AgentsChat.tsx functions', async () => {
    const chatSrc = readSrc('../src/pages/AgentsChat.tsx')
    const chatAst = ts.createSourceFile('AgentsChat.tsx', chatSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    const agentsFn = chatAst.statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === 'AgentsChat')
    assert.ok(agentsFn && agentsFn.body)

    // 1. Extract real `fromOther.current = ...` statement and execute it.
    let fromOtherStmt = null
    let followDecl = null
    for (const st of agentsFn.body.statements) {
      const txt = st.getText(chatAst)
      if (!fromOtherStmt && txt.startsWith('fromOther.current =')) fromOtherStmt = txt
      if (!followDecl && txt.includes('const follow = () =>') && txt.includes('setPick((was) =>')) {
        const visit = (n) => {
          if (ts.isVariableDeclaration(n) && ts.isIdentifier(n.name) && n.name.text === 'follow' && n.initializer) {
            followDecl = n.initializer.getText(chatAst)
          }
          ts.forEachChild(n, visit)
        }
        visit(st)
      }
    }
    assert.ok(fromOtherStmt, 'expected fromOther.current assignment in AgentsChat.tsx')
    assert.ok(followDecl, 'expected follow handler in AgentsChat.tsx')

    // Run real fromOther.current: must NOT call syncPickToTab when pickRef.current.explicit is true.
    let syncedTabs = []
    const fromOther = { current: null }
    const pickRef = { current: { s: 'gone-id', explicit: true } }
    new Function('env', `with (env) {\n${transpile(fromOtherStmt)}\n}`)({
      fromOther,
      pickRef,
      workspaceRef: { current: { focusedGroupId: 'g1', groups: [{ id: 'g1', tabs: [{ id: 't1', key: 'A', s: 's1' }], front: 't1' }] } },
      getFocusedTab: (w) => w.groups[0].tabs[0],
      mergeRemoteWorkspace: (_cur, inc) => inc,
      fromRemoteUpdate: { current: false },
      lastSharedSig: { current: null },
      sharedWorkspaceSignature: () => 'sig',
      user: 1,
      putWorkspace: () => {},
      syncPickToTab: (tab) => syncedTabs.push(tab),
    })
    const incomingWs = { focusedGroupId: 'g1', groups: [{ id: 'g1', tabs: [{ id: 't2', key: 'B', s: 's2' }], front: 't2' }] }
    fromOther.current(incomingWs)
    assert.equal(syncedTabs.length, 0, 'P2-8: fromOther must not call syncPickToTab while explicit deep link is active')
    pickRef.current = { s: 's1', explicit: false }
    fromOther.current(incomingWs)
    assert.equal(syncedTabs.length, 1, 'P2-8: fromOther must still sync normally when pick is not explicit')

    // 2. Run real `follow` handler for P3-12: changing ONLY tmux_pid/tmux_sock/tmux_sid must update pick!
    let curPick = { s: 'old', pane: '%1', host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: '/tmp/tmux-1000/default', tmuxPid: '1001', tmuxSid: '$0', explicit: true }
    let curSearch = '?s=old&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Falt&tmux_pid=2002&tmux_sid=%241'
    const followFn = new Function('env', `with (env) {\n${transpile('const _fn = ' + followDecl)}\nreturn _fn\n}`)({
      internalNav: { current: false },
      location: { pathname: '/agents', get search() { return curSearch } },
      isAgentsWorkbenchPath: (p, home) => p === '/agents' || (p === '/' && home !== 'hosts'),
      getPrefs: () => ({ defaultHome: 'agents' }),
      hasUrlAgentTarget: (q) => !!(q.get('s') || sn.parseStableSessionIdentity(q)),
      workspaceRef: { current: { focusedGroupId: 'g1', groups: [{ id: 'g1', tabs: [], front: null }] } },
      getFocusedTab: () => null,
      isDraftTabKey: (k) => typeof k === 'string' && k.startsWith('draft:'),
      hasPendingNewAgentAsk: () => false,
      named: { current: false },
      setNeedsJump: () => {},
      frontPick: () => null,
      exitedAgentsOn: false,
      readPick: () => ({
        s: 'old',
        pane: '%1',
        ...sn.parseStableSessionIdentity(new URLSearchParams(curSearch)),
        explicit: true,
      }),
      setPick: (updater) => {
        curPick = typeof updater === 'function' ? updater(curPick) : updater
      },
      setGaveUp: () => {},
      stack: false,
      setScreen: () => {},
    })
    followFn()
    assert.equal(curPick.tmuxPid, '2002', 'P3-12: follow must update pick when only tmux_pid/tmux_sock/tmux_sid changed')
    assert.equal(curPick.tmuxSock, '/tmp/tmux-1000/alt')
    assert.equal(curPick.tmuxSid, '$1')

    // 3. Extract real `openPeer` from AgentsChat.tsx and run both in-list recovery and full-href fallback!
    let openPeerInit = null
    const visitPeer = (n) => {
      if (ts.isVariableDeclaration(n) && ts.isIdentifier(n.name) && n.name.text === 'openPeer' && n.initializer) {
        openPeerInit = n.initializer.getText(chatAst)
      }
      ts.forEachChild(n, visitPeer)
    }
    visitPeer(chatAst)
    assert.ok(openPeerInit, 'expected openPeer in AgentsChat.tsx')
    const pickedTargets = []
    const assignedUrls = []
    const sLive = { id: 'live-sess', host_id: 5, persistence: 'tmux', mux_session: 'dev', tmux_session_id: '$0', meta: { t: 'tmux', session_id: '$0', server_pid: '2002', socket_path: '/tmp/tmux-1000/alt', workspaces: [] } }
    const liveEntry = { key: sn.agentKey(sLive, '%1'), s: sLive, pane: '%1' }
    const makeOpenPeer = (entries, all) =>
      new Function('env', `with (env) {\n${transpile('const _fn = ' + openPeerInit)}\nreturn _fn\n}`)({
        useCallback: (fn) => fn,
        parseStableSessionIdentity: sn.parseStableSessionIdentity,
        resolveAgentDeepLink: sn.resolveAgentDeepLink,
        tmuxKey: (s) => `${s.host_id}|tmux|${s.mux_session}`,
        peerHref: ps.peerHref,
        entries,
        all,
        onPick: (t, how) => pickedTargets.push({ t, how }),
        window: { open: (u) => assignedUrls.push(u), location: { assign: (u) => assignedUrls.push(u) } },
      })
    const fullHref = '/agents?s=stale-id&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Falt&tmux_pid=2002&tmux_sid=%240'
    makeOpenPeer([liveEntry], [sLive])('stale-id', '%1', undefined, fullHref)
    assert.equal(pickedTargets.length, 1, 'P3-10: openPeer must resolve stale peer ID via stable identity in href')
    assert.equal(pickedTargets[0].t.s.id, 'live-sess')
    makeOpenPeer([], [])('stale-id', '%1', undefined, fullHref)
    assert.equal(assignedUrls[0], fullHref, 'P3-10: openPeer fallback navigation must keep full href with stable identity')
  })

  // --- P3-11 (REAL Terminal.tsx ended cursor effect) ---
  await check('P3-11: Terminal.tsx restores cursorBlink, cursorInactiveStyle, and desktop focus when ended flips back to false', async () => {
    const termSrc = readSrc('../src/pages/Terminal.tsx')
    const termAst = ts.createSourceFile('Terminal.tsx', termSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    let endedEffectBody = null
    const visit = (n) => {
      if (ts.isCallExpression(n) && ts.isIdentifier(n.expression) && n.expression.text === 'useEffect' && n.arguments.length === 2) {
        const txt = n.getText(termAst)
        if (txt.includes('cursorInactiveStyle') && txt.includes('[ended]')) {
          endedEffectBody = n.arguments[0].getText(termAst)
        }
      }
      ts.forEachChild(n, visit)
    }
    visit(termAst)
    assert.ok(endedEffectBody, 'expected ended cursor useEffect in Terminal.tsx')
    const calls = { blur: 0, focus: 0 }
    const term = {
      options: { cursorBlink: true, cursorInactiveStyle: 'outline' },
      blur: () => calls.blur++,
      focus: () => calls.focus++,
    }
    const runEffect = (endedVal) =>
      new Function('env', `with (env) {\n${transpile('const _fn = ' + endedEffectBody)}\nreturn _fn()\n}`)({
        ended: endedVal,
        termRef: { current: term },
        activeRef: { current: true },
        isTouch: false,
        setComposer: () => {},
      })
    runEffect(true)
    assert.equal(term.options.cursorBlink, false)
    assert.equal(term.options.cursorInactiveStyle, 'none')
    assert.equal(calls.blur, 1)
    runEffect(false)
    assert.equal(term.options.cursorBlink, true, 'P3-11: cursorBlink must be restored when ended becomes false')
    assert.equal(term.options.cursorInactiveStyle, 'outline', 'P3-11: cursorInactiveStyle must be restored when ended becomes false')
    assert.equal(calls.focus, 1, 'P3-11: desktop terminal must refocus when reopened in place while active')
  })

  // --- Review3 #1 (P2, #2 residual): single and batch close BEFORE first post-deploy poll ---
  await check('Review3 #1 (P2): TerminalTabs single and batch close before first post-deploy poll must NOT reopen closed tabs', async () => {
    const tabsSrc = readSrc('../src/pages/TerminalTabs.tsx')
    const tabsAst = ts.createSourceFile('TerminalTabs.tsx', tabsSrc, ts.ScriptTarget.ES2022, true, ts.ScriptKind.TSX)
    const compFn = tabsAst.statements.find((s) => ts.isFunctionDeclaration(s) && s.name?.text === 'TerminalTabs')
    assert.ok(compFn && compFn.body)
    const findVarInit = (stmts, name) => {
      for (const st of stmts) {
        if (!ts.isVariableStatement(st)) continue
        for (const d of st.declarationList.declarations) {
          if (ts.isIdentifier(d.name) && d.name.text === name && d.initializer) return d.initializer.getText(tabsAst)
        }
      }
      return null
    }
    const applyFeedInit = findVarInit(compFn.body.statements, 'applyFeed')
    const keepTabsInit = findVarInit(compFn.body.statements, 'keepTabs')
    const endTabInit = findVarInit(compFn.body.statements, 'endTab')
    const applyBatchClosedInit = findVarInit(compFn.body.statements, 'applyBatchClosed')
    assert.ok(applyFeedInit && keepTabsInit && endTabInit && applyBatchClosedInit, 'expected applyFeed, keepTabs, endTab, applyBatchClosed in TerminalTabs.tsx')
    const js = transpile(
      `const applyFeed = ${applyFeedInit}\nconst keepTabs = ${keepTabsInit}\nconst endTab = ${endTabInit}\nconst applyBatchClosed = ${applyBatchClosedInit}`,
    )

    const S1 = { id: 'aaaa1111aaaa1111aaaa1111aaaa1111', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work1' }
    const S2 = { id: 'bbbb2222bbbb2222bbbb2222bbbb2222', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work2' }
    const S3 = { id: 'cccc3333cccc3333cccc3333cccc3333', host_id: 1, state: 'running', persistence: 'tmux', mux_session: 'work3' }
    let serverInst = 'inst-1'
    let serverList = [S1, S2, S3]
    let keptStore = null
    const postCalls = []
    let feedSeq = 0

    const env = {
      useCallback: (fn) => fn,
      sessionsLoadedRef: { current: false },
      instanceRef: { current: null },
      userRef: { current: undefined },
      userGen: { current: -1 },
      reopening: { current: false },
      leftRef: { current: false },
      pendingKeepTabsRef: { current: null },
      mountedReqIdRef: { current: 0 },
      endedAt: { current: new Map() },
      loadRef: { current: () => {} },
      tabsRef: { current: [S1, S2, S3] },
      currentRef: { current: S1.id },
      prePushTabsRef: { current: null },
      nextRouteAfterClosingTab: () => null,
      nextRouteAfterBatchClose: () => null,
      navigate: () => {},
      authGen: () => 1,
      isActiveSessionState: (st) => st === 'running' || st === 'reconnecting',
      isExplicitlyClosedSession: () => false,
      inPlace: (x) => x,
      markRead: () => {},
      setSessions: () => {},
      setInitialError: () => {},
      setListAt: () => {},
      errorText: (e) => String(e),
      readKept: () => keptStore,
      writeKept: (v) => {
        keptStore = v
      },
      keptOpen: (k, running) => running.some((s) => s.host_id === k.host_id && s.mux_session === k.open.name),
      choiceOf: (s) => ({ kind: s.persistence, name: s.mux_session }),
      estimateSize: () => ({ cols: 80, rows: 24 }),
      KEPT_FRESH: 3600_000,
      toast: () => {},
      t: (k) => k,
      probeBootstrap: async () => ({ instance: serverInst, user: { id: 1 } }),
      api: async (method, path, body, opts) => {
        if (method === 'GET' && path === '/api/sessions') {
          opts?.onResponse?.({ headers: new Headers({ 'X-Corral-Instance': serverInst }) })
          return serverList
        }
        if (method === 'POST' && path === '/api/sessions') {
          postCalls.push(body)
          return S1
        }
        return {}
      },
    }
    const { applyFeed, endTab, applyBatchClosed } = new Function('env', `with (env) {\n${js}\nreturn { applyFeed, endTab, applyBatchClosed }\n}`)(env)
    const poll = () => {
      const fetchedAt = Date.now()
      let inst = null
      void env.api('GET', '/api/sessions', undefined, {
        onResponse: (r) => {
          inst = r.headers.get('X-Corral-Instance')
        },
      }).then((raw) => {
        feedSeq++
        applyFeed({
          raw,
          sessions: raw,
          failed: false,
          error: null,
          fetchedAt,
          readAtGw: 1000,
          instance: inst,
          signedIn: env.authGen(),
          seq: feedSeq,
        })
      })
    }
    env.loadRef.current = () => poll()
    const settle = () => new Promise((r) => setTimeout(r, 80))

    // Initial poll on inst-1 records S1, S2, S3 in keptStore.
    poll()
    await settle()
    assert.equal(keptStore?.instance, 'inst-1')
    assert.equal(keptStore?.tabs?.length, 3)

    // Gateway deploys to inst-2 preserving all 3 IDs. BEFORE any poll on inst-2 finishes,
    // user manually closes S1 (single close).
    serverInst = 'inst-2'
    serverList = [S2, S3]
    endTab(S1.id)
    await settle()
    assert.equal(postCalls.length, 0, `Review3 #1 single close before first post-deploy poll must NOT reopen S1, got POST: ${JSON.stringify(postCalls)}`)
    assert.equal(keptStore?.instance, 'inst-2')
    assert.equal(keptStore?.tabs?.length, 2)

    // Gateway deploys again to inst-3 preserving S2, S3. BEFORE any poll on inst-3 finishes,
    // user batch-closes S3 keeping S2.
    serverInst = 'inst-3'
    serverList = [S2]
    applyBatchClosed(S2, [S3])
    await settle()
    assert.equal(postCalls.length, 0, `Review3 #1 batch close before first post-deploy poll must NOT reopen S3, got POST: ${JSON.stringify(postCalls)}`)
    assert.equal(keptStore?.instance, 'inst-3')
    assert.equal(keptStore?.tabs?.length, 1)
  })

  // --- Review3 #2 (P2, #7 residual): tmux_pid link must NOT match candidate whose server_pid has not arrived ---
  await check('Review3 #2 (P2): tmux_pid deep link rejects unverified candidate without server_pid and reports pending wait state', async () => {
    const prefsStub = toDataUrl(`export const setChromeColor = () => {}\n`)
    const chatSendUrl = toDataUrl(
      transpile(readSrc('../src/terminal/chatSend.ts')).replace(/from\s+['"]\.\.\/prefs['"]/, `from '${prefsStub}'`),
    )
    const { tmuxKey } = await import(chatSendUrl)

    const sock = '/tmp/tmux-1000/custom'
    const sNoMeta = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: sock,
      // First summary has NOT arrived yet (no meta / server_pid).
    }
    const stable = { host: 5, mux: 'tmux', muxSession: 'dev', tmuxSock: sock, tmuxPid: '1001', tmuxSid: '$0' }
    const pick = { s: '11111111111111111111111111111111', explicit: true, stable }
    const entriesNoMeta = [{ key: tmuxKey(sNoMeta), s: sNoMeta }]

    assert.equal(sn.tmuxServerMatches(sNoMeta, sock, '1001'), false, 'Review3 #2: tmuxServerMatches must return false when wantPid is set and candidate has no server_pid yet')
    assert.equal(sn.sessionMatchesStableIdentity(sNoMeta, stable), false, 'Review3 #2: sessionMatchesStableIdentity must not match unverified tmux session')
    assert.equal(sn.resolveAgentDeepLink(entriesNoMeta, [sNoMeta], pick, { tmuxKey }), undefined, 'Review3 #2: resolveAgentDeepLink must not prematurely select unverified tmux server')
    assert.equal(typeof sn.hasPendingTmuxServerIdentity, 'function', 'Review3 #2: hasPendingTmuxServerIdentity helper must be exported')
    assert.equal(sn.hasPendingTmuxServerIdentity([sNoMeta], stable, false), true, 'Review3 #2: UI must wait while candidate tmux session has not reported server_pid')

    // Once summary arrives with a DIFFERENT server_pid (2002), still must not match and stop waiting (session_gone).
    const sWrongPid = { ...sNoMeta, meta: { t: 'tmux', session_id: '$0', server_pid: '2002', socket_path: sock, workspaces: [] } }
    assert.equal(sn.resolveAgentDeepLink([{ key: tmuxKey(sWrongPid), s: sWrongPid }], [sWrongPid], pick, { tmuxKey }), undefined)
    assert.equal(sn.hasPendingTmuxServerIdentity([sWrongPid], stable, false), false, 'Review3 #2: once server_pid arrives and differs, stop waiting so session_gone is shown')

    // Once summary arrives with the MATCHING server_pid (1001), resolve cleanly.
    const sRightPid = { ...sNoMeta, meta: { t: 'tmux', session_id: '$0', server_pid: '1001', socket_path: sock, workspaces: [] } }
    const hit = sn.resolveAgentDeepLink([{ key: tmuxKey(sRightPid), s: sRightPid }], [sRightPid], pick, { tmuxKey })
    assert.equal(hit?.s.id, sRightPid.id, 'Review3 #2: must match once matching server_pid arrives')
  })

  // --- Review3 #3 (P3): tmux rename migrates server-scoped tmuxKey tabs/pins and stays compatible with legacy keys ---
  await check('Review3 #3 (P3): sessionRenamePolicy migrates server-scoped tmuxKey workspace tabs/pins and legacy host|tmux|name keys', async () => {
    const prefsStub = toDataUrl(`export const setChromeColor = () => {}\n`)
    const chatSendUrl = toDataUrl(
      transpile(readSrc('../src/terminal/chatSend.ts')).replace(/from\s+['"]\.\.\/prefs['"]/, `from '${prefsStub}'`),
    )
    const renamePolicyUrl = toDataUrl(transpile(readSrc('../src/terminal/sessionRenamePolicy.ts')))
    const tabPolicyUrl = toDataUrl(transpile(readSrc('../src/terminal/agentTabPolicy.ts')))
    const { tmuxKey } = await import(chatSendUrl)
    const rp = await import(renamePolicyUrl)
    const tp = await import(tabPolicyUrl)

    const s1 = {
      id: '11111111111111111111111111111111',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '',
      meta: { t: 'tmux', session_id: '$0', server_pid: '1001', socket_path: '/tmp/tmux-1000/default', workspaces: [] },
    }
    const s2 = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: 'alt',
      meta: { t: 'tmux', session_id: '$0', server_pid: '2002', socket_path: '/tmp/tmux-1000/alt', workspaces: [] },
    }
    const key1 = tmuxKey(s1)
    const key2 = tmuxKey(s2)
    assert.equal(
      rp.tmuxEntryKey(5, 'dev', { tmuxSocket: 'alt', tmuxSocketPath: '/tmp/tmux-1000/alt', tmuxServerPid: '2002' }),
      key2,
      'Review3 #3: tmuxEntryKey with server identity must match tmuxKey(s)',
    )
    assert.equal(typeof rp.tmuxRenameMigrationKeys, 'function', 'Review3 #3: tmuxRenameMigrationKeys must be exported')
    assert.equal(typeof rp.migratePinnedKeys, 'function', 'Review3 #3: migratePinnedKeys must be exported')
    assert.equal(typeof rp.upgradeLegacyTmuxKeys, 'function', 'Review3 #3: upgradeLegacyTmuxKeys must be exported')

    // Workspace with pinned tabs for both tmux servers (same session name "dev").
    const ws = {
      groups: [
        {
          id: 'g1',
          front: 't2',
          tabs: [
            { id: 't1', key: key1, s: s1.id, kind: 'pinned' },
            { id: 't2', key: key2, s: s2.id, kind: 'pinned' },
          ],
        },
      ],
      focusedGroupId: 'g1',
    }
    const { oldKeys, newKey } = rp.tmuxRenameMigrationKeys({
      host_id: 5,
      tmuxSocket: 'alt',
      tmuxSocketPath: '/tmp/tmux-1000/alt',
      tmuxServerPid: '2002',
      oldMuxSession: 'dev',
      newMuxSession: 'ops',
    })
    assert.equal(newKey, '5|tmux|/tmp/tmux-1000/alt#2002|ops')

    // Migrate workspace across oldKeys: s2's tab must migrate, s1's tab must remain untouched.
    let curWs = ws
    let wsChanged = false
    for (const ok of oldKeys) {
      const m = tp.migrateWorkspaceKey(curWs, ok, newKey)
      if (m.changed) {
        curWs = m.state
        wsChanged = true
      }
    }
    assert.equal(wsChanged, true, 'Review3 #3: renaming server-scoped tmux session must migrate workspace tab')
    assert.equal(curWs.groups[0].tabs[0].key, key1, 'other tmux server tab must not be modified')
    assert.equal(curWs.groups[0].tabs[1].key, newKey, 'renamed tmux server tab must move to new server-scoped key')

    // Migrate pinnedAgents: s2 moves, s1 untouched.
    const pinMig = rp.migratePinnedKeys([key1, key2], oldKeys, newKey)
    assert.equal(pinMig.changed, true)
    assert.deepEqual(pinMig.pins, [key1, newKey])

    // Legacy compatibility: pre-upgrade persisted `5|tmux|dev` migrates on rename and upgrades unambiguously.
    const legacyPinMig = rp.migratePinnedKeys(['5|tmux|dev'], oldKeys, newKey)
    assert.equal(legacyPinMig.changed, true)
    assert.deepEqual(legacyPinMig.pins, [newKey])
    const upgradedUnique = rp.upgradeLegacyTmuxKeys(['5|tmux|dev'], [s1])
    assert.equal(upgradedUnique.changed, true)
    assert.deepEqual(upgradedUnique.keys, [key1])
    const upgradedAmbig = rp.upgradeLegacyTmuxKeys(['5|tmux|dev'], [s1, s2])
    assert.equal(upgradedAmbig.changed, false, 'legacy pin must not guess when two tmux servers have the same name')
    assert.deepEqual(upgradedAmbig.keys, ['5|tmux|dev'])
  })

  // --- Review3 #4 (P3): resolveAlertAgentTitle uses resolveAgentDeepLink & never lets exited row beat live moved pane ---
  await check('Review3 #4 (P3): resolveAlertAgentTitle prefers live moved tmux pane over historical exited row on original session', async () => {
    const reactStub = toDataUrl(`export const useEffect = () => {}; export const useState = (v) => [typeof v === 'function' ? v() : v, () => {}]\n`)
    const apiStub = toDataUrl(`export const api = async () => []; export const authGen = () => 1; export const onAuthChange = () => () => {}\n`)
    const loadRetryStub = toDataUrl(`export const bindLoadRetryBrowserEvents = () => () => {}; export const createLoadRetryController = () => ({ trigger() {}, retryNow() {}, onVisibilityChange() {}, onOnline() {}, markLoaded() {}, reset() {}, cancel() {}, isAutoRetrying: () => false, isFatalStopped: () => false, isInFlight: () => false }); export const isRetryableBootError = () => false\n`)
    const prefsStub = toDataUrl(`export const getPrefs = () => ({ notifySubagents: 'needs', notifyNeeds: true }); export const usePrefs = getPrefs\n`)
    const pushStub = toDataUrl(`export const isPushConnected = () => false; export const isPushHostCovered = () => false; export const onPushAgents = () => () => {}; export const onPushStateChange = () => () => {}; export const watchPushHosts = () => () => {}\n`)
    const pushLogicStub = toDataUrl(`export const AGENTS_COVER_GAIN_THROTTLE_MS = 2500; export const agentsNextPollDelay = () => 3000; export const allVisibleHostsCovered = () => false; export const createAgentsHintCoalescer = () => ({ trigger() {}, cancel() {} }); export const createSessionsFreshness = () => ({ seq: 0, dirtySeq: 0, lastSuccessStartSeq: 0, lastFailed: false }); export const markSessionsDirty = (s) => s; export const beginSessionsRead = (s) => ({ state: s, startSeq: 1 }); export const succeedSessionsRead = (s) => s; export const failSessionsRead = (s) => s; export const isSessionsListCurrent = () => false; export const needsSessionsCatchUp = () => false\n`)
    const askScreenStub = toDataUrl(`export const readAskScreen = () => null\n`)
    const menuStub = toDataUrl(`export const asksQuestion = () => false; export const choices = () => []; export const codexAsk = () => null; export const devinAsk = () => null; export const promptBlock = () => null; export const question = () => ''\n`)
    const sideStateUrl = toDataUrl(transpile(readSrc('../src/terminal/sideState.ts')))
    const tmuxRowUrl = toDataUrl(
      transpile(readSrc('../src/terminal/tmuxRow.ts'))
        .replace(/from\s+['"]\.\/askScreen['"]/, `from '${askScreenStub}'`)
        .replace(/from\s+['"]\.\/menu['"]/, `from '${menuStub}'`),
    )
    const agentsUrl = toDataUrl(
      transpile(readSrc('../src/terminal/agents.ts'))
        .replace(/from\s+['"]react['"]/, `from '${reactStub}'`)
        .replace(/from\s+['"]\.\.\/api['"]/, `from '${apiStub}'`)
        .replace(/from\s+['"]\.\.\/loadRetry['"]/, `from '${loadRetryStub}'`)
        .replace(/from\s+['"]\.\.\/prefs['"]/, `from '${prefsStub}'`)
        .replace(/from\s+['"]\.\/pushEvents['"]/, `from '${pushStub}'`)
        .replace(/from\s+['"]\.\/pushEventsLogic['"]/, `from '${pushLogicStub}'`)
        .replace(/from\s+['"]\.\/sessionName['"]/, `from '${sessionNameUrl}'`)
        .replace(/from\s+['"]\.\/sideState['"]/, `from '${sideStateUrl}'`)
        .replace(/from\s+['"]\.\/tmuxRow['"]/, `from '${tmuxRowUrl}'`),
    )
    const ag = await import(agentsUrl)
    ag.setExitedAgentsEnabled(true)

    const sDev = {
      id: '11111111111111111111111111111111',
      host_id: 5,
      host_name: 'box',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '',
      meta: {
        t: 'tmux',
        session_id: '$0',
        server_pid: '1001',
        socket_path: '/tmp/tmux-1000/default',
        workspaces: [
          {
            id: '@1',
            name: 'win1',
            agents: [
              { pane_id: '%1', agent: 'claude', status: 'idle', title: 'Old Historical Task', exited: true, instance_id: 'inst-old' },
            ],
          },
        ],
      },
    }
    const sOps = {
      id: '22222222222222222222222222222222',
      host_id: 5,
      host_name: 'box',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'ops',
      tmux_session_id: '$1',
      tmux_socket: '',
      meta: {
        t: 'tmux',
        session_id: '$1',
        server_pid: '1001',
        socket_path: '/tmp/tmux-1000/default',
        workspaces: [
          {
            id: '@2',
            name: 'win2',
            agents: [
              { pane_id: '%1', agent: 'claude', status: 'working', title: 'Live Moved Agent', exited: false, instance_id: 'inst-live' },
            ],
          },
        ],
      },
    }
    ag.noteSessions([sDev, sOps])

    // Valid original s=sDev.id: must prefer live moved pane on sOps, NOT historical exited row on sDev.
    const titleValidId = ag.resolveAlertAgentTitle(
      `/agents?s=${sDev.id}&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Fdefault&tmux_pid=1001&tmux_sid=%240`,
    )
    assert.equal(titleValidId, 'Live Moved Agent', `Review3 #4 (valid ID): got ${titleValidId}, want Live Moved Agent`)

    // Stale s=deadbeef...: must ALSO prefer live moved pane on sOps, NOT historical exited row on sDev.
    const titleStaleId = ag.resolveAlertAgentTitle(
      `/agents?s=deadbeefdeadbeefdeadbeefdeadbeef&pane=%251&host=5&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Fdefault&tmux_pid=1001&tmux_sid=%240`,
    )
    assert.equal(titleStaleId, 'Live Moved Agent', `Review3 #4 (stale ID): got ${titleStaleId}, want Live Moved Agent`)

    // Unverified tmux_pid (candidate has no server_pid yet): must return undefined (fail closed).
    const sUnverified = {
      id: '33333333333333333333333333333333',
      host_id: 6,
      host_name: 'box2',
      state: 'running',
      persistence: 'tmux',
      mux_session: 'dev',
      tmux_session_id: '$0',
      tmux_socket: '/tmp/tmux-1000/custom',
      meta: {
        t: 'tmux',
        session_id: '$0',
        socket_path: '/tmp/tmux-1000/custom',
        workspaces: [{ id: '@1', name: 'win', agents: [{ pane_id: '%1', agent: 'claude', status: 'working', title: 'Unverified Server' }] }],
      },
    }
    ag.noteSessions([sUnverified])
    const titleUnverified = ag.resolveAlertAgentTitle(
      `/agents?s=deadbeefdeadbeefdeadbeefdeadbeef&pane=%251&host=6&mux=tmux&mux_session=dev&tmux_sock=%2Ftmp%2Ftmux-1000%2Fcustom&tmux_pid=1001&tmux_sid=%240`,
    )
    assert.equal(titleUnverified, undefined, 'Review3 #4 + #2: resolveAlertAgentTitle must fail closed when tmux_pid is unverified')
  })
}

// ---------------------------------------------------------------------------
// P1-1 Browser E2E: Open /t/<id>, simulate clean gateway restart with
// PRESERVED session ID (WS sends end: closed / server shutting down, then
// gateway returns on a new instance with the same session ID), verify BOTH:
//   (a) auto-reconnect reopens the live WS in place on /t/<id>, AND
//   (b) manual reconnect button also reopens the live WS in place on /t/<id>.
// ---------------------------------------------------------------------------
function findChrome() {
  for (const p of ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome', '/usr/bin/google-chrome-stable']) {
    if (existsSync(p)) return p
  }
  const cacheDir = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(cacheDir)) {
    for (const d of readdirSync(cacheDir)) {
      if (!d.startsWith('chromium')) continue
      for (const rel of ['chrome-linux/chrome', 'chrome-linux64/chrome']) {
        const p = join(cacheDir, d, rel)
        if (existsSync(p)) return p
      }
    }
  }
  return null
}

function wsAcceptKey(secKey) {
  return createHash('sha1').update(secKey + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64')
}

function encodeWsFrame(opcode, payloadBuf) {
  const len = payloadBuf.length
  let header
  if (len < 126) {
    header = Buffer.from([0x80 | opcode, len])
  } else if (len < 65536) {
    header = Buffer.alloc(4)
    header[0] = 0x80 | opcode
    header[1] = 126
    header.writeUInt16BE(len, 2)
  } else {
    header = Buffer.alloc(10)
    header[0] = 0x80 | opcode
    header[1] = 127
    header.writeBigUInt64BE(BigInt(len), 2)
  }
  return Buffer.concat([header, payloadBuf])
}

function attachMinimalWs(socket) {
  // A close frame ends our side of the socket, but the same chunk (or a later
  // one) can still carry a ping; writing after end() threw
  // ERR_STREAM_WRITE_AFTER_END and crashed the whole script in precheck.
  const writable = () => !socket.destroyed && !socket.writableEnded
  const safeWrite = (frame) => {
    if (writable()) socket.write(frame)
  }
  socket.on('error', () => {})
  const sendText = (obj) => safeWrite(encodeWsFrame(0x1, Buffer.from(JSON.stringify(obj), 'utf8')))
  const sendBinary = (str) => safeWrite(encodeWsFrame(0x2, Buffer.from(str, 'utf8')))
  // Consume incoming frames (masked from browser) so TCP buffer never stalls; reply to ping.
  let buf = Buffer.alloc(0)
  socket.on('data', (chunk) => {
    if (!writable()) return
    buf = Buffer.concat([buf, chunk])
    while (buf.length >= 2) {
      const opcode = buf[0] & 0x0f
      const masked = (buf[1] & 0x80) !== 0
      let len = buf[1] & 0x7f
      let off = 2
      if (len === 126) {
        if (buf.length < 4) return
        len = buf.readUInt16BE(2)
        off = 4
      } else if (len === 127) {
        if (buf.length < 10) return
        len = Number(buf.readBigUInt64BE(2))
        off = 10
      }
      const need = off + (masked ? 4 : 0) + len
      if (buf.length < need) return
      const payload = Buffer.alloc(len)
      if (masked) {
        const mask = buf.subarray(off, off + 4)
        for (let i = 0; i < len; i++) payload[i] = buf[off + 4 + i] ^ mask[i & 3]
      } else {
        buf.copy(payload, 0, off, off + len)
      }
      buf = buf.subarray(need)
      if (opcode === 0x8) {
        socket.end()
        return
      }
      if (opcode === 0x9) {
        safeWrite(encodeWsFrame(0xa, payload))
      } else if (opcode === 0x1) {
        try {
          const m = JSON.parse(payload.toString('utf8'))
          if (m.t === 'ping') sendText({ t: 'pong', ts: m.ts })
        } catch {}
      }
    }
  })
  return { sendText, sendBinary, close: () => { try { socket.end() } catch {} } }
}

const MIME = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.json': 'application/json',
  '.woff2': 'font/woff2',
}

async function runP11BrowserE2E() {
  const chromeBin = findChrome()
  if (!chromeBin) throw new Error('chromium binary not found')
  const cacheBase = join(webDir, 'node_modules', '.cache', 'notify-round2-test')
  mkdirSync(cacheBase, { recursive: true })
  const distDir = await appDist()

  const SESS_ID = 'aaaa1111aaaa1111aaaa1111aaaa1111'
  let instance = 'inst-gen-1'
  let epoch = 'epoch-gen-1'
  let sessionAlive = true
  let wsOpens = 0
  const wsQueries = []
  const activeWs = new Set()
  let postSessionCalls = 0
  let keptCloseTriggered = false

  const makeSession = () => ({
    id: SESS_ID,
    host_id: 1,
    host_name: 'dev-host',
    state: 'running',
    created_at: 1700000000,
    viewers: 1,
    cols: 120,
    rows: 32,
    title: 'work',
    recording: false,
    persistence: 'tmux',
    mux_session: 'work',
    tmux_session_id: '$0',
    tmux_socket: '',
  })

  const server = http.createServer((req, res) => {
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    const p = u.pathname
    const json = (code, body) => {
      res.writeHead(code, {
        'Content-Type': 'application/json',
        'X-Corral-Instance': instance,
      })
      res.end(JSON.stringify(body))
    }

    if (p === '/api/bootstrap') {
      return json(200, {
        setup: false,
        instance,
        version: 'test',
        user: { id: 1, username: 'admin', role: 'admin', is_admin: true },
        features: { agents: true },
      })
    }
    if (p === '/api/me') return json(200, { id: 1, username: 'admin', role: 'admin', is_admin: true })
    if (p === '/api/hosts') {
      return json(200, [{ id: 1, name: 'dev-host', address: '127.0.0.1', port: 22, username: 'alice', auth: 'password' }])
    }
    if (p === '/api/hosts/1') {
      return json(200, { id: 1, name: 'dev-host', address: '127.0.0.1', port: 22, username: 'alice', auth: 'password' })
    }
    if (p === '/api/sessions' && req.method === 'GET') {
      return json(200, sessionAlive ? [makeSession()] : [])
    }
    if (p === '/api/sessions' && req.method === 'POST') {
      postSessionCalls++
      sessionAlive = true
      return json(200, makeSession())
    }
    if (p === `/api/sessions/${SESS_ID}` && req.method === 'GET') {
      if (!sessionAlive) return json(404, { error: 'not found' })
      return json(200, makeSession())
    }
    if (p === `/api/sessions/${SESS_ID}` && req.method === 'DELETE') {
      sessionAlive = false
      keptCloseTriggered = true
      return json(200, { ok: true })
    }
    if (p.startsWith('/api/')) return json(200, {})

    // Static files from web/dist
    let rel = p === '/' ? 'index.html' : p.replace(/^\/+/, '')
    let fp = join(distDir, rel)
    if (!existsSync(fp) || statSync(fp).isDirectory()) fp = join(distDir, 'index.html')
    const ext = extname(fp)
    res.writeHead(200, { 'Content-Type': MIME[ext] || 'application/octet-stream' })
    res.end(readFileSync(fp))
  })

  server.on('upgrade', (req, socket) => {
    const key = req.headers['sec-websocket-key']
    if (!key) return socket.destroy()
    const u = new URL(req.url || '/', 'http://127.0.0.1')
    socket.write(
      'HTTP/1.1 101 Switching Protocols\r\n' +
        'Upgrade: websocket\r\n' +
        'Connection: Upgrade\r\n' +
        `Sec-WebSocket-Accept: ${wsAcceptKey(key)}\r\n\r\n`,
    )
    if (u.pathname === `/api/sessions/${SESS_ID}/ws`) {
      wsOpens++
      wsQueries.push(u.search)
      const ws = attachMinimalWs(socket)
      activeWs.add(ws)
      socket.on('close', () => activeWs.delete(ws))
      const banner = `LIVE_OUTPUT_${instance}_${wsOpens}\r\n`
      ws.sendText({
        t: 'hello',
        reset: true,
        offset: 0,
        epoch,
        state: 'running',
        conn_gen: wsOpens,
        version: 'test',
        instance,
      })
      ws.sendBinary(banner)
      ws.sendText({ t: 'live' })
      return
    }
    if (u.pathname === '/api/events/ws') {
      const ws = attachMinimalWs(socket)
      ws.sendText({ t: 'hello', instance })
      return
    }
    socket.destroy()
  })

  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port
  const baseUrl = `http://127.0.0.1:${port}`

  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))
  const chrome = spawn(
    chromeBin,
    [
      '--headless',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ],
    {
      stdio: ['ignore', 'ignore', 'pipe'],
      env: { ...process.env, XDG_CONFIG_HOME: userDataDir, XDG_CACHE_HOME: userDataDir },
    },
  )

  let cdpPort = null
  const cdpReady = new Promise((resolvePort, rejectPort) => {
    let errBuf = ''
    const tm = setTimeout(() => rejectPort(new Error('chromium devtools timeout: ' + errBuf)), 60000)
    chrome.stderr.on('data', (d) => {
      errBuf += d.toString()
      const m = errBuf.match(/DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)\//)
      if (m) {
        clearTimeout(tm)
        resolvePort(Number(m[1]))
      }
    })
  })

  try {
    cdpPort = await cdpReady
    const target = await waitPageTarget(cdpPort)
    const cdp = new WebSocket(target.webSocketDebuggerUrl)
    await new Promise((r) => cdp.addEventListener('open', r, { once: true }))
    let msgId = 0
    const pending = new Map()
    cdp.addEventListener('message', (ev) => {
      const m = JSON.parse(ev.data)
      if (m.id && pending.has(m.id)) {
        const p = pending.get(m.id)
        pending.delete(m.id)
        if (m.error) p.reject(new Error(m.error.message))
        else p.resolve(m.result)
      }
    })
    const send = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = ++msgId
        pending.set(id, { resolve: res, reject: rej })
        cdp.send(JSON.stringify({ id, method, params }))
      })
    const evalJS = async (expression) => {
      const r = await send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })
      if (r.exceptionDetails) throw new Error('eval error: ' + JSON.stringify(r.exceptionDetails))
      return r.result?.value
    }
    const waitFor = async (desc, fn, timeoutMs = 15000) => {
      const end = Date.now() + timeoutMs
      while (Date.now() < end) {
        if (await fn()) return
        await new Promise((r) => setTimeout(r, 150))
      }
      throw new Error('timeout waiting for: ' + desc)
    }

    await send('Emulation.setDeviceMetricsOverride', { width: 1280, height: 800, deviceScaleFactor: 1, mobile: false })
    await send('Page.navigate', { url: `${baseUrl}/t/${SESS_ID}` })

    // 1. Initial connection opens live WS #1
    await waitFor('initial live WS #1', () => wsOpens >= 1)
    await waitFor('initial connected UI', () =>
      evalJS(`document.body.innerText.includes('LIVE_OUTPUT_inst-gen-1_1') || !!document.querySelector('.xterm')`),
    )

    // 2. Clean gateway restart with PRESERVED session ID: send state: closed / server shutting down
    instance = 'inst-gen-2'
    epoch = 'epoch-gen-2'
    for (const ws of [...activeWs]) {
      ws.sendText({ t: 'state', state: 'closed', reason: 'server shutting down' })
      ws.close()
    }

    // 3. Auto-reconnect countdown finishes (~3s) and POST /api/sessions returns the SAME SESS_ID.
    //    Terminal MUST reopen WS #2 in place on /t/<SESS_ID>!
    await waitFor('auto-reconnect opens WS #2 with same session ID', () => wsOpens >= 2, 12000)
    await waitFor('ended banner cleared after auto-reconnect', () =>
      evalJS(`!document.querySelector('.term-end, .ended-bar, [data-ended="true"]') && location.pathname === '/t/${SESS_ID}'`),
      5000,
    )

    // 4. Simulate a SECOND clean shutdown where user clicks manual Reconnect button:
    //    Send state: closed / server shutting down, wait for the Reconnect button, click it, verify WS #3 opens!
    instance = 'inst-gen-3'
    epoch = 'epoch-gen-3'
    for (const ws of [...activeWs]) {
      ws.sendText({ t: 'state', state: 'closed', reason: 'server shutting down' })
      ws.close()
    }
    await waitFor('manual reconnect button appears', () =>
      evalJS(`Array.from(document.querySelectorAll('button')).some((b) => /重连|Reconnect|重新连接/i.test(b.textContent || ''))`),
      5000,
    )
    const clicked = await evalJS(`(() => {
      const btn = Array.from(document.querySelectorAll('button')).find((b) => /重连|Reconnect|重新连接/i.test(b.textContent || ''))
      if (!btn) return false
      btn.click()
      return true
    })()`)
    assert.equal(clicked, true, 'must find and click manual reconnect button')
    await waitFor('manual reconnect opens WS #3 with same session ID', () => wsOpens >= 3, 10000)

    // Verify reopened WS did NOT send stale offset from before restart
    assert.ok(!wsQueries[1].includes('offset='), `reopened WS #2 should reset offset, got query ${wsQueries[1]}`)
    assert.ok(!wsQueries[2].includes('offset='), `reopened WS #3 should reset offset, got query ${wsQueries[2]}`)
    assert.ok(postSessionCalls >= 2, `expected POST /api/sessions for auto + manual reconnect, got ${postSessionCalls}`)
    assert.equal(keptCloseTriggered, false)

    cdp.close()
  } finally {
    chrome.kill('SIGKILL')
    server.close()
    await new Promise((r) => chrome.once('exit', r))
    try {
      rmSync(userDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 50 })
    } catch {
      /* ignore best-effort cleanup */
    }
  }
}

await runUnitRepros()
if (process.env.SKIP_BROWSER !== '1') {
  await check('P1-1 Browser E2E: clean gateway restart with preserved session ID auto-reconnects and manual-reconnects in place', runP11BrowserE2E)
}

if (failures.length > 0) {
  console.error(`\n${failures.length} check(s) FAILED.`)
  process.exit(1)
}
console.log('\nAll Round 2 checks PASSED!')
