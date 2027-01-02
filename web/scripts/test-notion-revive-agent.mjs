import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitGeometryStable, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
const reviveSrc = readFileSync(join(webDir, 'src/terminal/reviveExited.ts'), 'utf8')
const agentsChatSrc = readFileSync(join(webDir, 'src/pages/AgentsChat.tsx'), 'utf8')
const convoSrc = readFileSync(join(webDir, 'src/terminal/Conversation.tsx'), 'utf8')
const newAgentSrc = readFileSync(join(webDir, 'src/terminal/newAgent.tsx'), 'utf8')
const i18nSrc = readFileSync(join(webDir, 'src/i18n.ts'), 'utf8')

function loadReviveModule() {
  const compiled = ts.transpileModule(reviveSrc, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const mod = { exports: {} }
  new Function('exports', 'module', compiled)(mod.exports, mod)
  return mod.exports
}

function runUnitAndSourceChecks() {
  const { normalizeRevivableKind, pickLiveMuxSessionForRevive, resolveExitedRevivePlan } = loadReviveModule()

  // 1. normalizeRevivableKind: all 5 revivable agents (matching backend agentKinds) + exclusions
  assert.equal(normalizeRevivableKind('claude'), 'claude')
  assert.equal(normalizeRevivableKind('Claude Code'), 'claude')
  assert.equal(normalizeRevivableKind('codex'), 'codex')
  assert.equal(normalizeRevivableKind('Codex'), 'codex')
  assert.equal(normalizeRevivableKind('agy'), 'agy')
  assert.equal(normalizeRevivableKind('antigravity'), 'agy')
  assert.equal(normalizeRevivableKind('Antigravity'), 'agy')
  assert.equal(normalizeRevivableKind('opencode'), 'opencode')
  assert.equal(normalizeRevivableKind('OpenCode'), 'opencode')
  assert.equal(normalizeRevivableKind('devin'), 'devin')
  assert.equal(normalizeRevivableKind('Devin'), 'devin')

  assert.equal(normalizeRevivableKind('gemini'), null)
  assert.equal(normalizeRevivableKind('gemini-cli'), null)
  assert.equal(normalizeRevivableKind('pi'), null)
  assert.equal(normalizeRevivableKind('pi-agent'), null)
  assert.equal(normalizeRevivableKind('terminal'), null)
  assert.equal(normalizeRevivableKind(''), null)
  assert.equal(normalizeRevivableKind(null), null)
  assert.equal(normalizeRevivableKind(undefined), null)
  assert.equal(normalizeRevivableKind('bash'), null)

  // 2. pickLiveMuxSessionForRevive priority
  const mkSess = (overrides) => ({
    id: 's1',
    host_id: 10,
    persistence: 'herdr',
    mux_session: 'default',
    state: 'running',
    standalone_exited: undefined,
    meta: { t: 'herdr', lost: false },
    ...overrides,
  })

  // Priority (1): entrySession itself if live mux
  const liveSelf = mkSess({ id: 'self-live' })
  assert.equal(pickLiveMuxSessionForRevive(liveSelf, [mkSess({ id: 'other' })])?.id, 'self-live')

  // Priority (2): same host + same persistence + same normalized mux_session ('' === 'default')
  const standaloneEntry = mkSess({ id: 'ex-1', standalone_exited: { instance_id: 'i1' }, persistence: 'tmux', mux_session: '' })
  const h1 = mkSess({ id: 'h-default', persistence: 'herdr', mux_session: 'default' })
  const tOther = mkSess({ id: 't-work', persistence: 'tmux', mux_session: 'work' })
  const tDefault = mkSess({ id: 't-default', persistence: 'tmux', mux_session: 'default' })
  assert.equal(pickLiveMuxSessionForRevive(standaloneEntry, [h1, tOther, tDefault])?.id, 't-default')

  // Priority (3): same host live herdr before tmux when no exact mux_session match
  const standaloneWork = mkSess({ id: 'ex-2', standalone_exited: { instance_id: 'i2' }, persistence: 'tmux', mux_session: 'missing' })
  assert.equal(pickLiveMuxSessionForRevive(standaloneWork, [tOther, h1])?.id, 'h-default')

  // Priority (4): same host live tmux when no herdr is live
  const lostHerdr = mkSess({ id: 'h-lost', persistence: 'herdr', meta: { t: 'herdr', lost: true } })
  const otherHostHerdr = mkSess({ id: 'h-other-host', host_id: 20, persistence: 'herdr' })
  assert.equal(pickLiveMuxSessionForRevive(standaloneWork, [lostHerdr, otherHostHerdr, tOther])?.id, 't-work')

  // No live mux on same host -> null
  const reconnectingTmux = mkSess({ id: 't-reconn', persistence: 'tmux', state: 'reconnecting' })
  assert.equal(pickLiveMuxSessionForRevive(standaloneWork, [lostHerdr, otherHostHerdr, reconnectingTmux]), null)

  // 3. resolveExitedRevivePlan
  assert.equal(
    resolveExitedRevivePlan({ exited: false, standaloneExited: false, rawAgent: 'claude', rowSession: 's1', cwd: '/repo' }),
    null,
  )
  assert.equal(
    resolveExitedRevivePlan({ exited: true, rawAgent: 'pi', rowSession: 's1', cwd: '/repo' }),
    null,
  )
  assert.equal(
    resolveExitedRevivePlan({ exited: true, rawAgent: 'terminal', rowSession: 's1', cwd: '/repo' }),
    null,
  )
  assert.equal(
    resolveExitedRevivePlan({ exited: true, rawAgent: 'claude', rowSession: '__no_session__', cwd: '   ', noSessionSentinel: '__no_session__' }),
    null,
  )

  const direct = resolveExitedRevivePlan({
    exited: true,
    rawAgent: 'antigravity',
    rowSession: 'agy-sess-42',
    cwd: '/work/proj',
    wsLabel: 'My Feature',
    paneLabel: 'pane-1',
    noSessionSentinel: '__no_session__',
  })
  assert.deepEqual(direct, {
    kind: 'agy',
    resumeId: 'agy-sess-42',
    dir: '/work/proj',
    label: 'My Feature',
    canDirectLaunch: true,
  })

  // Fallback when missing resumeId (or sentinel) but has cwd
  const fallbackDirOnly = resolveExitedRevivePlan({
    standaloneExited: true,
    rawAgent: 'codex',
    rowSession: '__no_session__',
    cwd: '/work/codex',
    wsLabel: '~',
    paneLabel: 'fallback-pane',
    noSessionSentinel: '__no_session__',
  })
  assert.deepEqual(fallbackDirOnly, {
    kind: 'codex',
    resumeId: '',
    dir: '/work/codex',
    label: 'fallback-pane',
    canDirectLaunch: false,
  })

  // Fallback when missing cwd but has resumeId
  const fallbackSessOnly = resolveExitedRevivePlan({
    standaloneExited: true,
    rawAgent: 'devin',
    boundSession: 'devin-99',
    cwd: '',
    tabLabel: 'Tab Label',
  })
  assert.deepEqual(fallbackSessOnly, {
    kind: 'devin',
    resumeId: 'devin-99',
    dir: '',
    label: 'Tab Label',
    canDirectLaunch: false,
  })

  assert.equal(
    resolveExitedRevivePlan({ exited: true, rawAgent: 'gemini', rowSession: 'g-1', cwd: '/tmp/g' }),
    null,
  )

  // Label truncation to 80 chars
  const longLabelPlan = resolveExitedRevivePlan({
    exited: true,
    rawAgent: 'opencode',
    rowSession: 'oc-1',
    cwd: '/tmp/oc',
    wsLabel: 'x'.repeat(120),
  })
  assert.equal(longLabelPlan.label.length, 80)

  // 4. Source invariants: menu hygiene + revive wiring + i18n
  assert.match(
    agentsChatSrc,
    /const renameItem = \(e: Entry\): MenuItem \| null => \{\s*const r = e\.row\s*if \(e\.s\.persistence !== 'herdr' \|\| !r \|\| r\.lost \|\| r\.a\.exited \|\| e\.s\.standalone_exited \|\| !r\.wsId\) return null/,
    'renameItem must exclude exited rows',
  )
  assert.match(
    agentsChatSrc,
    /const unlinkItem = \(e: Entry\): MenuItem \| null => \{\s*const r = e\.row\s*if \(e\.s\.persistence !== 'herdr' \|\| !r \|\| r\.lost \|\| r\.a\.exited \|\| e\.s\.standalone_exited \|\| !r\.a\.parent_pane/,
    'unlinkItem must exclude exited rows',
  )
  assert.match(
    agentsChatSrc,
    /const linkItem = \(e: Entry\): MenuItem \| null => \{\s*const r = e\.row\s*if \(e\.s\.persistence !== 'herdr' \|\| !r \|\| r\.lost \|\| r\.a\.exited \|\| e\.s\.standalone_exited \|\| r\.a\.parent_pane/,
    'linkItem must exclude exited rows',
  )
  assert.match(
    agentsChatSrc,
    /const isHerdrLive = e\.s\.persistence === 'herdr' && !!r && !r\.lost && !r\.a\.exited && !isStandaloneExited/,
    'fallbackRowMenu isHerdrLive must exclude exited rows',
  )
  assert.match(agentsChatSrc, /\/api\/exited-agents\/dismiss/, 'AgentsChat must call /api/exited-agents/dismiss')
  assert.match(agentsChatSrc, /if \(!res\?\.dismissed\)/, 'dismissExitedEntry must check res?.dismissed before toasting')
  assert.match(agentsChatSrc, /composerBlock\.reasonCode === 'exited' && onReviveExited/, 'ComposerBox must render revive button on exited composer block')
  assert.match(convoSrc, /className="convo-state-actions"/, 'ConvoEmptyState must wrap actions in .convo-state-actions')
  assert.match(newAgentSrc, /initialTab\?: 'new' \| 'resume'/, 'NewAgentDialog must accept initialTab')
  assert.match(newAgentSrc, /initialResumeQuery\?: string/, 'NewAgentDialog must accept initialResumeQuery')

  // Verify reviveEntry never calls close_pane
  const reviveStart = agentsChatSrc.indexOf('const reviveEntry = async')
  const reviveEnd = agentsChatSrc.indexOf('const dismissExitedEntry = async', reviveStart)
  assert.ok(reviveStart > 0 && reviveEnd > reviveStart, 'reviveEntry must be defined before dismissExitedEntry')
  assert.doesNotMatch(agentsChatSrc.slice(reviveStart, reviveEnd), /close_pane/, 'reviveEntry must NEVER call close_pane')

  for (const key of ['agents.revive', 'agents.reviving', 'agents.revived', 'agents.dismissExited', 'agents.exitedDismissed']) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) || []
    assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en (found ${matches.length})`)
  }

  console.log('notion-revive-agent: unit & source hygiene checks passed')
}

function findChromium() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
  ].filter(Boolean)
  const pwCache = join(homedir(), '.cache', 'ms-playwright')
  if (existsSync(pwCache)) {
    try {
      for (const entry of readdirSync(pwCache).sort().reverse()) {
        if (entry.startsWith('chromium_headless_shell-')) {
          candidates.push(join(pwCache, entry, 'chrome-headless-shell-linux64', 'chrome-headless-shell'))
        } else if (entry.startsWith('chromium-')) {
          candidates.push(join(pwCache, entry, 'chrome-linux64', 'chrome'))
        }
      }
    } catch {
      // ignore
    }
  }
  return candidates.find((p) => existsSync(p))
}

function openCdpSocket(wsUrl) {
  return new Promise((resolve, reject) => {
    const ws = new globalThis.WebSocket(wsUrl)
    ws.addEventListener('open', () => resolve({
      send: (str) => ws.send(str),
      onMessage: (fn) => ws.addEventListener('message', (ev) => fn(String(ev.data))),
      close: () => { try { ws.close() } catch {} },
    }), { once: true })
    ws.addEventListener('error', (ev) => reject(new Error(`CDP WS error: ${ev?.message || 'error'}`)), { once: true })
  })
}

async function runBrowserChecks(bin) {
  const shotsDir = process.env.REVIVE_SHOTS_DIR || ''
  if (shotsDir) mkdirSync(shotsDir, { recursive: true })

  const html = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>
${appCss}
${termCss}
html, body { margin: 0; padding: 0; width: 100%; height: 100%; }
.fixture-shell {
  min-height: 100vh; display: flex; flex-direction: column; justify-content: space-between;
  background: var(--term-bg); color: var(--term-fg);
  padding: 16px; box-sizing: border-box; gap: 24px;
}
.fixture-col {
  width: 100%; max-width: 780px; margin: 0 auto; display: flex; flex-direction: column; gap: 24px;
}
.fixture-shell.light {
  --term-bg: #ffffff;
  --term-fg: #18181b;
  --term-fg-2: #52525b;
  --term-fg-3: #71717a;
  --term-line: rgba(24, 24, 27, 0.10);
  --term-line-strong: rgba(24, 24, 27, 0.18);
  --term-hover: rgba(24, 24, 27, 0.05);
  --term-accent-text: #2563eb;
  --term-danger-text: #dc2626;
}
.fixture-shell.dark {
  --term-bg: #111216;
  --term-fg: #f4f4f5;
  --term-fg-2: #a1a1aa;
  --term-fg-3: #71717a;
  --term-line: rgba(244, 244, 245, 0.10);
  --term-line-strong: rgba(244, 244, 245, 0.20);
  --term-hover: rgba(244, 244, 245, 0.06);
  --term-accent-text: #60a5fa;
  --term-danger-text: #f87171;
}
</style>
<script>
window.__renderReviveFixture = function(theme) {
  document.documentElement.dataset.theme = theme;
  document.documentElement.className = theme;
  document.body.innerHTML = \`
    <div class="term-root agents-chat fixture-shell \${theme}">
      <div class="fixture-col">
        <div class="convo-col">
          <div class="convo-state" id="empty-state">
            <div class="convo-state-body">
              <div class="convo-state-icon" aria-hidden="true">
                <span class="convo-state-badge">A</span>
              </div>
              <h2 class="convo-state-title">已退出</h2>
              <p class="convo-state-desc">智能体已退出，无法再发送消息。</p>
              <div class="convo-state-actions" id="empty-actions">
                <button type="button" class="btn btn-primary convo-state-action" id="empty-revive">
                  <span>恢复对话</span>
                </button>
                <button type="button" class="btn convo-state-action" id="empty-term">
                  <span>打开终端</span>
                </button>
              </div>
            </div>
          </div>
        </div>
        <div class="composer is-disabled is-empty-draft">
          <div class="composer-box is-disabled">
            <div class="composer-blocked-bar is-ended" id="blocked-bar" role="status">
              <span class="composer-blocked-dot" aria-hidden="true"></span>
              <span class="composer-blocked-text" id="blocked-text">智能体已退出，无法再发送消息。</span>
              <button type="button" class="btn btn-primary btn-sm composer-blocked-act" id="bar-revive">恢复对话</button>
              <button type="button" class="btn btn-ghost btn-sm composer-blocked-act" id="bar-term">打开终端</button>
            </div>
          </div>
        </div>
      </div>
    </div>
  \`;
  return true;
};
window.__measureReviveFixture = function() {
  const rect = (id) => {
    const el = document.getElementById(id);
    if (!el) return null;
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return {
      left: r.left, top: r.top, right: r.right, bottom: r.bottom,
      width: r.width, height: r.height,
      bg: cs.backgroundColor, color: cs.color,
      scrollWidth: el.scrollWidth, clientWidth: el.clientWidth,
    };
  };
  return {
    viewportW: window.innerWidth,
    docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    emptyState: rect('empty-state'),
    emptyActions: rect('empty-actions'),
    emptyRevive: rect('empty-revive'),
    emptyTerm: rect('empty-term'),
    blockedBar: rect('blocked-bar'),
    blockedText: rect('blocked-text'),
    barRevive: rect('bar-revive'),
    barTerm: rect('bar-term'),
  };
};
</script>
</head>
<body></body>
</html>`

  const server = http.createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(html)
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port
  const baseDir = join(homedir(), 'tmp', 'corral-devtools')
  mkdirSync(baseDir, { recursive: true })
  const userDataDir = mkdtempSync(join(baseDir, 'notion-revive-chrome-'))
  const debugPort = 22000 + Math.floor(Math.random() * 18000)

  const chrome = spawn(
    bin,
    [
      ...testBrowserFlags,
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      `--remote-debugging-port=${debugPort}`,
      `--user-data-dir=${userDataDir}`,
      '--window-size=1440,900',
      'about:blank',
    ],
    { stdio: 'ignore', detached: true },
  )

  let ws = null
  try {
    const target = await waitPageTarget(debugPort, 20000)
    ws = await openCdpSocket(target.webSocketDebuggerUrl)
    let nextId = 1
    const pending = new Map()
    ws.onMessage((raw) => {
      const msg = JSON.parse(raw)
      if (msg.id && pending.has(msg.id)) {
        const { resolve, reject } = pending.get(msg.id)
        pending.delete(msg.id)
        if (msg.error) reject(new Error(msg.error.message || JSON.stringify(msg.error)))
        else resolve(msg.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((resolve, reject) => {
        const id = nextId++
        pending.set(id, { resolve, reject })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expr) => {
      const res = await cdp('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true })
      if (res.exceptionDetails) {
        throw new Error(`JS error: ${res.exceptionDetails.text || JSON.stringify(res.exceptionDetails)}`)
      }
      return res.result?.value
    }

    await cdp('Page.enable')
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await new Promise((r) => setTimeout(r, 250))

    const viewports = [
      { w: 390, h: 844, mobile: true },
      { w: 820, h: 1024, mobile: false },
      { w: 1280, h: 800, mobile: false },
      { w: 1440, h: 900, mobile: false },
      { w: 2560, h: 1440, mobile: false },
    ]

    const assertPairLayout = (tag, container, a, b) => {
      assert.ok(a.width >= 44 && a.height >= 32, `${tag}: primary button too small ${a.width}x${a.height}`)
      assert.ok(b.width >= 44 && b.height >= 32, `${tag}: secondary button too small ${b.width}x${b.height}`)
      assert.ok(a.left >= container.left - 1 && a.right <= container.right + 1, `${tag}: primary overflows container`)
      assert.ok(b.left >= container.left - 1 && b.right <= container.right + 1, `${tag}: secondary overflows container`)
      assert.ok(a.scrollWidth <= a.clientWidth + 1, `${tag}: primary text clipped`)
      assert.ok(b.scrollWidth <= b.clientWidth + 1, `${tag}: secondary text clipped`)
      const sameRow = Math.abs((a.top + a.bottom) / 2 - (b.top + b.bottom) / 2) <= 2.0
      if (sameRow) {
        assert.ok(b.left >= a.right + 6, `${tag}: buttons overlap or touch horizontally (${a.right} vs ${b.left})`)
        assert.ok(Math.abs(a.height - b.height) <= 2.0, `${tag}: button heights mismatched (${a.height} vs ${b.height})`)
      } else {
        assert.ok(b.top >= a.bottom + 6, `${tag}: wrapped buttons overlap vertically (${a.bottom} vs ${b.top})`)
      }
      assert.notEqual(a.bg, 'rgba(0, 0, 0, 0)', `${tag}: primary button must have filled accent background`)
      assert.notEqual(a.bg, b.bg, `${tag}: primary and secondary backgrounds must differ`)
    }

    for (const vp of viewports) {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width: vp.w,
        height: vp.h,
        deviceScaleFactor: 2,
        mobile: vp.mobile,
      })
      await waitViewportReady(evalJson, vp.w, vp.h, { mobile: vp.mobile })

      for (const theme of ['light', 'dark']) {
        await evalJson(`window.__renderReviveFixture(${JSON.stringify(theme)})`)
        const m = await waitGeometryStable(evalJson, 'window.__measureReviveFixture()', `${vp.w}-${theme}`)
        const tag = `${vp.w}x${vp.h}-${theme}`
        assert.equal(m.docOverflowX, false, `${tag}: document horizontal overflow`)
        assertPairLayout(`${tag} empty-state`, m.emptyActions, m.emptyRevive, m.emptyTerm)
        assertPairLayout(`${tag} composer-blocked-bar`, m.blockedBar, m.barRevive, m.barTerm)

        // Ensure blocked text doesn't overlap buttons
        const textOverlapRevive =
          m.blockedText.left < m.barRevive.right - 1 &&
          m.blockedText.right > m.barRevive.left + 1 &&
          m.blockedText.top < m.barRevive.bottom - 1 &&
          m.blockedText.bottom > m.barRevive.top + 1
        assert.equal(textOverlapRevive, false, `${tag}: blocked text overlaps revive button`)

        if (shotsDir && (vp.w === 390 || vp.w === 1440)) {
          const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
          writeFileSync(join(shotsDir, `revive-${vp.w}-${theme}.png`), Buffer.from(data, 'base64'))
        }
      }
    }
    console.log('notion-revive-agent: headless Chrome multi-viewport checks (390/820/1280/1440/2560 x light/dark) passed')
  } finally {
    try { ws?.close() } catch {}
    await stopProcessGroup(chrome)
    await closeHttpServer(server)
    rmSync(userDataDir, { recursive: true, force: true })
  }
}

runUnitAndSourceChecks()
const bin = findChromium()
if (typeof globalThis.WebSocket !== 'function') {
  console.log('notion-revive-agent: skipped (requires Node 22+ WebSocket)')
  process.exit(0)
} else if (!bin) {
  console.log('notion-revive-agent: skipping headless Chrome checks (no Chromium binary found)')
} else {
  await runBrowserChecks(bin)
}
