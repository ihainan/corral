import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. Unit tests for version/commit deduplication (S3) & source contracts
// ============================================================================
{
  const i18nStub = toDataUrl(
    `export const formatList = (xs) => xs.join(', ')
export const getLang = () => 'en'
export const hasKey = () => false
export const relTime = () => ''
export const t = (k) => k`,
  )
  const pageTextSrc = readSrc('../src/pages/pageText.ts')
    .replace(/from '\.\.\/i18n'/, `from '${i18nStub}'`)
    .replace(/import type \{[^}]*\} from '\.\.\/api'\r?\n?/, '')
  const { formatVersionWithCommit } = await import(toDataUrl(transpile(pageTextSrc)))

  assert.equal(
    formatVersionWithCommit('v0.2.0-workbench-20261213-115350-a7447430', 'a7447430'),
    'v0.2.0-workbench-20261213-115350-a7447430',
    'must not duplicate commit already embedded in version',
  )
  assert.equal(
    formatVersionWithCommit('v0.2.0-workbench-20261213-115350-a7447430', 'a74474301234'),
    'v0.2.0-workbench-20261213-115350-a7447430',
    'must not duplicate longer commit whose short prefix is already embedded',
  )
  assert.equal(
    formatVersionWithCommit('v0.2.0', 'a7447430'),
    'v0.2.0 (a7447430)',
    'must append commit when version does not include it',
  )
  assert.equal(formatVersionWithCommit('v0.2.0', 'unknown'), 'v0.2.0')
  assert.equal(formatVersionWithCommit('', ''), 'dev')

  // Both SystemStatusPanel and Settings About use formatVersionWithCommit.
  assert.match(readSrc('../src/pages/AdminSystemSettings.tsx'), /formatVersionWithCommit\(status\.version,\s*status\.commit\)/)
  assert.match(readSrc('../src/pages/Settings.tsx'), /formatVersionWithCommit\(boot\?\.version,\s*boot\?\.commit\)/)

  // M7: Settings.tsx uses BackButton (ChevronLeft), not ArrowLeft.
  assert.doesNotMatch(readSrc('../src/pages/Settings.tsx'), /<ArrowLeft\b/)
  assert.match(readSrc('../src/pages/Settings.tsx'), /<BackButton\b/)

  // M8: Settings subpages do not repeat the page heading.
  assert.doesNotMatch(readSrc('../src/pages/AccessTokens.tsx'), /<h2>\{t\('tokens\.title'\)\}<\/h2>/)
  assert.doesNotMatch(readSrc('../src/pages/CustomKeys.tsx'), /<h2>\{t\('keybar\.customizeTitle'\)\}<\/h2>/)
  assert.match(readSrc('../src/pages/Settings.tsx'), /<SubscriptionsSection via=\{props\.subscriptionsVia\} heading=\{false\} \/>/)

  // L8: SubscriptionCard does not place raw cooldown duration beside updated timestamp.
  assert.doesNotMatch(readSrc('../src/pages/Subscriptions.tsx'), /subs-cooldown-tag/)
}

// ============================================================================
// 2. Real headless Chromium geometry checks across 390, 820, 1024, 1440 (light & dark)
// ============================================================================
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

async function runBrowserChecks(bin) {
  const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
  const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')

  const html = `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}</style>
<style>
  .test-box { position: relative; }
</style>
<script>
const SVG_SM = '<svg width="16" height="16" viewBox="0 0 16 16"><circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" stroke-width="1.5"/></svg>';
function rect(el) {
  const r = el.getBoundingClientRect();
  return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
}
function linesOf(el) {
  const range = document.createRange();
  range.selectNodeContents(el);
  const rects = [...range.getClientRects()].filter((r) => r.width > 0.5 && r.height > 0.5);
  if (rects.length > 0) {
    const tops = [];
    for (const r of rects) {
      if (!tops.some((t) => Math.abs(t - r.top) <= 3)) tops.push(r.top);
    }
    return tops.length;
  }
  const r = el.getBoundingClientRect();
  const lh = parseFloat(getComputedStyle(el).lineHeight) || 20;
  return Math.max(1, Math.round(r.height / lh));
}
function intersects(a, b) {
  return !(a.right <= b.left + 1 || a.left >= b.right - 1 || a.bottom <= b.top + 1 || a.top >= b.bottom - 1);
}

window.__setTheme = function(theme) {
  document.documentElement.setAttribute('data-theme', theme);
};

window.__measureToast = function(lang, mode) {
  document.documentElement.lang = lang;
  document.documentElement.classList.toggle('term-mode', mode !== 'page');
  const msg = lang === 'en'
    ? 'Corral has been updated. Reload to use the new version.'
    : 'Corral 已更新，刷新后使用新版本。';
  const linkTxt = lang === 'en' ? 'Changelog' : '更新日志';
  const actTxt = lang === 'en' ? 'Reload' : '刷新';

  let bgHtml = '';
  if (mode === 'phone-list') {
    bgHtml =
      '<div class="term-root light" style="position:fixed;inset:0;display:flex;flex-direction:column;">' +
        '<header class="term-bar" style="height:44px;flex:none;display:flex;align-items:center;padding:0 12px;"><span>Agents</span></header>' +
        '<div class="agents-list agents-phone" style="flex:1;min-height:0;">' +
          '<div class="list-toolbar">' +
            '<label class="list-search"><input type="search" placeholder="Filter agents" /></label>' +
            '<div class="list-toolbar-end">' +
              '<button type="button" class="agents-phone-mine">' + (lang === 'en' ? 'Needs you' : '等你处理') + '</button>' +
              '<button type="button" class="icon-btn list-order-btn">' + SVG_SM + '</button>' +
              '<button type="button" class="icon-btn list-broadcast-btn">' + SVG_SM + '</button>' +
              '<button type="button" class="icon-btn list-new-btn">' + SVG_SM + '</button>' +
            '</div>' +
          '</div>' +
        '</div>' +
        '<nav class="tabbar" style="position:fixed;left:0;right:0;bottom:0;height:49px;"></nav>' +
      '</div>';
  } else if (mode === 'chat') {
    bgHtml =
      '<div class="term-root light" style="position:fixed;inset:0;display:flex;flex-direction:column;">' +
        '<div class="agent-tabs" style="height:38px;flex:none;"></div>' +
        '<div class="convo-bar" style="height:44px;flex:none;"><span>Chat Header</span></div>' +
        '<div class="convo-body" style="flex:1;min-height:0;"></div>' +
      '</div>';
  }

  document.body.innerHTML = bgHtml +
    '<div class="toasts" aria-live="polite">' +
      '<div class="toast has-action has-link has-acts is-sticky" role="status">' +
        '<span class="toast-ic">' + SVG_SM + '</span>' +
        '<span class="toast-msg">' + msg + '</span>' +
        '<div class="toast-acts">' +
          '<a class="toast-link" href="#">' + linkTxt + '</a>' +
          '<button type="button" class="toast-action">' + actTxt + '</button>' +
        '</div>' +
        '<button type="button" class="icon-btn toast-close">' + SVG_SM + '</button>' +
      '</div>' +
    '</div>';

  // Mirror ToastProvider's term-mode dynamic placement for chat mode.
  const toastsEl = document.querySelector('.toasts');
  if (mode === 'chat') {
    const convoBody = document.querySelector('.convo-body');
    const cbRect = convoBody.getBoundingClientRect();
    let topBottom = Math.round(cbRect.top);
    for (const bar of document.querySelectorAll('.term-bar, .agent-tabs, .convo-bar')) {
      const br = bar.getBoundingClientRect();
      if (br.bottom > topBottom) topBottom = Math.round(br.bottom);
    }
    toastsEl.style.top = (topBottom + 8) + 'px';
    toastsEl.style.bottom = 'auto';
  }

  const toastRect = rect(document.querySelector('.toast'));
  const msgEl = document.querySelector('.toast-msg');
  const linkEl = document.querySelector('.toast-link');
  const actEl = document.querySelector('.toast-action');
  const closeEl = document.querySelector('.toast-close');
  const toolbarEl = document.querySelector('.agents-phone .list-toolbar');
  const convoBarEl = document.querySelector('.convo-bar');
  const tabbarEl = document.querySelector('.tabbar');
  return {
    toast: toastRect,
    msg: rect(msgEl),
    msgLines: linesOf(msgEl),
    link: rect(linkEl),
    action: rect(actEl),
    close: rect(closeEl),
    overlapsToolbar: toolbarEl ? intersects(toastRect, rect(toolbarEl)) : false,
    overlapsConvoBar: convoBarEl ? intersects(toastRect, rect(convoBarEl)) : false,
    overlapsTabbar: tabbarEl ? intersects(toastRect, rect(tabbarEl)) : false,
  };
};

window.__measurePhoneToolbar = function(lang) {
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  document.body.innerHTML =
    '<div class="term-root light" style="width:100vw;">' +
      '<div class="agents-list agents-phone">' +
        '<div class="list-toolbar">' +
          '<label class="list-search"><input type="search" placeholder="' + (lang === 'en' ? 'Filter agents' : '筛选智能体') + '" /></label>' +
          '<div class="list-toolbar-end">' +
            '<button type="button" class="agents-phone-mine">' + (lang === 'en' ? 'Needs you' : '等你处理') + '</button>' +
            '<button type="button" class="icon-btn list-order-btn">' + SVG_SM + '</button>' +
            '<button type="button" class="icon-btn list-broadcast-btn">' + SVG_SM + '</button>' +
            '<button type="button" class="icon-btn list-new-btn">' + SVG_SM + '</button>' +
          '</div>' +
        '</div>' +
      '</div>' +
    '</div>';
  const tb = document.querySelector('.agents-phone .list-toolbar');
  const items = [
    document.querySelector('.list-search'),
    document.querySelector('.agents-phone-mine'),
    document.querySelector('.list-order-btn'),
    document.querySelector('.list-broadcast-btn'),
    document.querySelector('.list-new-btn'),
  ].map((el) => rect(el));
  return {
    scrollW: tb.scrollWidth,
    clientW: tb.clientWidth,
    items,
  };
};

window.__measureVersionGrid = function(inModal) {
  document.documentElement.classList.remove('term-mode');
  const gridHtml =
    '<dl class="admin-sys-status-grid">' +
      '<div class="admin-sys-stat admin-sys-stat-version"><dt>版本与提交</dt><dd class="mono">v0.2.0-workbench-20261213-115350-a7447430</dd></div>' +
      '<div class="admin-sys-stat"><dt>运行时长</dt><dd class="tnum">24 分钟</dd></div>' +
      '<div class="admin-sys-stat"><dt>数据目录占用</dt><dd class="tnum">380 MB</dd></div>' +
      '<div class="admin-sys-stat"><dt>录像目录占用</dt><dd class="tnum">369 MB</dd></div>' +
      '<div class="admin-sys-stat"><dt>当前在线会话</dt><dd class="tnum">4</dd></div>' +
      '<div class="admin-sys-stat"><dt>辅助进程</dt><dd>已启用</dd></div>' +
    '</dl>';
  document.body.innerHTML = inModal
    ? '<div class="sm-body" style="max-width:670px;margin:0 auto;">' + gridHtml + '</div>'
    : '<main class="page">' + gridHtml + '</main>';
  const grid = document.querySelector('.admin-sys-status-grid');
  const cards = [...document.querySelectorAll('.admin-sys-stat')];
  const verDd = cards[0].querySelector('dd');
  return {
    gridWidth: rect(grid).width,
    versionCardWidth: rect(cards[0]).width,
    versionLines: linesOf(verDd),
    cardHeights: cards.map((c) => Math.round(rect(c).height)),
  };
};

window.__measureDirInput = function() {
  document.documentElement.classList.add('term-mode');
  document.body.innerHTML =
    '<div class="dialog new-agent-dialog" style="width:100%;max-width:560px;padding:16px;">' +
      '<div class="field"><label>Session</label><select class="select"><option>101 · herdr</option></select></div>' +
      '<div class="field"><label>Directory</label>' +
        '<div class="new-agent-dir-row">' +
          '<input class="input" value="/home/ihainan/shared/Projects/AI" />' +
          '<div class="new-agent-dir-btns">' +
            '<button type="button" class="btn new-agent-dir-browse">Browse</button>' +
            '<button type="button" class="btn new-agent-dir-browse">Worktree</button>' +
          '</div>' +
        '</div>' +
      '</div>' +
    '</div>';
  return {
    selectH: Math.round(rect(document.querySelector('.select')).height),
    dirInputH: Math.round(rect(document.querySelector('.new-agent-dir-row > .input')).height),
  };
};

window.__measureEnHeads = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="hosts-page keys-page">' +
      '<header class="hosts-head">' +
        '<div class="page-head hosts-head-inner">' +
          '<h1>Keys</h1>' +
          '<div class="spacer"></div>' +
          '<div class="keys-head-acts">' +
            '<button type="button" class="btn keys-import-btn">' + SVG_SM + '<span class="keys-act-label">Import private key</span></button>' +
            '<button type="button" class="btn btn-primary">' + SVG_SM + 'Generate key</button>' +
          '</div>' +
        '</div>' +
      '</header>' +
    '</main>' +
    '<main class="page" id="users-page">' +
      '<div class="page-head">' +
        '<a class="icon-btn phone-back" href="#">' + SVG_SM + '</a>' +
        '<h1>Users</h1>' +
        '<div class="spacer"></div>' +
        '<button type="button" class="icon-btn">' + SVG_SM + '</button>' +
        '<button type="button" class="hosts-add-btn">' + SVG_SM + '</button>' +
      '</div>' +
    '</main>';
  const keysH1 = document.querySelector('.keys-page h1');
  const keysActs = document.querySelector('.keys-head-acts');
  const usersH1 = document.querySelector('#users-page h1');
  const usersHead = document.querySelector('#users-page .page-head');
  return {
    keysH1Rect: rect(keysH1),
    keysH1Lines: linesOf(keysH1),
    keysActsRect: rect(keysActs),
    usersH1Rect: rect(usersH1),
    usersH1Lines: linesOf(usersH1),
    usersHeadHeight: Math.round(rect(usersHead).height),
  };
};

window.__measureMediumAndLight = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="page page-form" id="form-page"><div class="page-head"><h1>Add host</h1></div>' +
      '<div class="form-actions"><button class="btn">Cancel</button><button class="btn">Test</button><button class="btn btn-primary">Save</button></div>' +
    '</main>' +
    '<section class="subs-section" style="padding:12px;">' +
      '<div class="subs-list">' +
        '<article class="subs-card" id="sc1">' +
          '<div class="subs-windows">' +
            '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">Weekly</span><div class="subs-bar" id="b1"></div><span class="subs-win-val tnum">87% · 10h 39m</span></div></div>' +
            '<div class="subs-scoped-list"><div class="subs-win is-scoped"><div class="subs-win-row"><span class="subs-win-name">Fable</span><div class="subs-bar is-scoped" id="b2"></div><span class="subs-win-val tnum">0%</span></div></div></div>' +
          '</div>' +
        '</article>' +
        '<article class="subs-card" id="sc2">' +
          '<div class="subs-windows">' +
            '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">Weekly</span><div class="subs-bar" id="b3"></div><span class="subs-win-val tnum">14% · 5d 23h</span></div></div>' +
          '</div>' +
        '</article>' +
      '</div>' +
    '</section>' +
    '<div class="settings-group" style="margin:12px;">' +
      '<button type="button" class="setting setting-link setting-nav-row" id="nav-sess">' +
        '<span class="setting-row-ic">' + SVG_SM + '</span>' +
        '<span class="setting-label"><span>Sessions &amp; connections</span></span>' +
        '<span class="setting-nav-summary">Up to 50 sessions/user · 7d idle</span>' +
        '<span class="chev">' + SVG_SM + '</span>' +
      '</button>' +
      '<a class="setting setting-link" id="hint-link" href="#">' +
        '<span class="setting-label"><span>Quick start</span><span class="hint">Install, first setup, and connect a host with clear step-by-step instructions</span></span>' +
        '<span class="chev">' + SVG_SM + '</span>' +
      '</a>' +
    '</div>' +
    '<div class="admin-sys-presets is-wrap" style="padding:12px;">' +
      '<button class="btn preset-chip">+ Bark</button>' +
      '<button class="btn preset-chip">+ 钉钉群机器人</button>' +
      '<button class="btn preset-chip">+ 企业微信群机器人</button>' +
      '<button class="btn preset-chip">+ Slack</button>' +
    '</div>' +
    '<table class="desk-table desk-audit"><thead><tr><th class="desk-col-time">Time</th><th class="desk-col-user">User</th><th class="desk-col-act">Act</th><th class="desk-col-target">Target</th><th>Detail</th><th class="desk-col-ip">IP</th></tr></thead>' +
      '<tbody><tr><td>12:20</td><td>ihainan</td><td>Sign in</td><td>101</td><td>ok</td><td class="desk-col-ip tnum" id="audit-ip">192.168.100.101</td></tr></tbody></table>' +
    '<table class="desk-table desk-users"><thead><tr><th class="desk-col-user">User</th><th class="desk-col-role">Role</th><th class="desk-col-state">State</th><th class="desk-col-signIn">Sign-in</th><th class="desk-col-sessions">Sessions</th><th class="desk-col-active">Active</th><th class="desk-col-created">Created</th><th class="desk-col-menu"></th></tr></thead>' +
      '<tbody><tr><td>ihainan</td><td class="desk-col-role" id="user-role">Administrator</td><td>Enabled</td><td>Password</td><td>4</td><td>now</td><td>10-18</td><td></td></tr></tbody></table>';

  const formRect = rect(document.getElementById('form-page'));
  const saveBtn = rect(document.querySelector('#form-page .btn-primary'));
  const b1 = rect(document.getElementById('b1'));
  const b2 = rect(document.getElementById('b2'));
  const sc1 = rect(document.getElementById('sc1'));
  const sc2 = rect(document.getElementById('sc2'));
  const navSess = document.getElementById('nav-sess');
  const navLabel = navSess.querySelector('.setting-label');
  const navSum = navSess.querySelector('.setting-nav-summary');
  const hintLink = document.getElementById('hint-link');
  const hintChev = hintLink.querySelector('.chev');
  const chips = [...document.querySelectorAll('.admin-sys-presets > .preset-chip')].map((c) => ({
    h: Math.round(rect(c).height),
    lines: linesOf(c),
  }));
  const ipCell = document.getElementById('audit-ip');
  const roleCell = document.getElementById('user-role');
  return {
    formLeftMargin: Math.round(formRect.left),
    formRightMargin: Math.round(window.innerWidth - formRect.right),
    saveBtnWidth: Math.round(saveBtn.width),
    barDeltaLeft: Math.abs(b1.left - b2.left),
    barDeltaRight: Math.abs(b1.right - b2.right),
    cardHeightDelta: Math.abs(sc1.height - sc2.height),
    navLabelLines: linesOf(navLabel),
    navLabelBottom: rect(navLabel).bottom,
    navSumTop: rect(navSum).top,
    navSumOverflow: navSum.scrollWidth > navSum.clientWidth + 1,
    hintChevCenterDelta: Math.abs(
      (rect(hintChev).top + rect(hintChev).bottom) / 2 - (rect(hintLink).top + rect(hintLink).bottom) / 2,
    ),
    chips,
    ipOverflow: ipCell.scrollWidth > ipCell.clientWidth + 1,
    roleOverflow: roleCell.scrollWidth > roleCell.clientWidth + 1,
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

  const proc = spawn(
    bin,
    ['--headless', '--disable-gpu', '--no-sandbox', '--remote-debugging-port=0', 'about:blank'],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )

  const wsUrl = await new Promise((resolveWs, rejectWs) => {
    let stderr = ''
    const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${stderr}`)), 60000)
    proc.stderr.on('data', (chunk) => {
      stderr += chunk.toString()
      const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(stderr)
      if (m) {
        clearTimeout(timer)
        resolveWs(m[1])
      }
    })
    proc.on('exit', (code) => {
      clearTimeout(timer)
      rejectWs(new Error(`Chromium exited early (${code}): ${stderr}`))
    })
  })

  try {
    const cdpPort = new URL(wsUrl).port
    const targets = await (await fetch(`http://127.0.0.1:${cdpPort}/json/list`)).json()
    const pageTarget = targets.find((t) => t.type === 'page') ?? targets[0]
    const ws = new WebSocket(pageTarget.webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', rej, { once: true })
    })
    let nextId = 1
    const pending = new Map()
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(ev.data)
      if (msg.id && pending.has(msg.id)) {
        const { res, rej } = pending.get(msg.id)
        pending.delete(msg.id)
        if (msg.error) rej(new Error(msg.error.message))
        else res(msg.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = nextId++
        pending.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expr) => {
      const r = await cdp('Runtime.evaluate', { expression: expr, returnByValue: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const setViewport = async (width, height, mobile) => {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: mobile ? 2 : 1,
        mobile,
      })
      await cdp('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
    }

    await cdp('Page.enable')
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await new Promise((r) => setTimeout(r, 250))

    for (const theme of ['light', 'dark']) {
      await evalJson(`window.__setTheme(${JSON.stringify(theme)})`)

      // --- Phone 390x844 (touch) ---
      await setViewport(390, 844, true)
      for (const lang of ['zh-CN', 'en']) {
        const tList = await evalJson(`window.__measureToast(${JSON.stringify(lang)}, 'phone-list')`)
        assert.ok(tList.msgLines === 1 || tList.msg.width >= 240, `[${theme} ${lang} 390] toast msg width >= 240 (got ${tList.msg.width})`)
        assert.ok(tList.msgLines <= (lang === 'en' ? 2 : 1), `[${theme} ${lang} 390] toast msg lines (got ${tList.msgLines})`)
        assert.equal(tList.overlapsToolbar, false, `[${theme} ${lang} 390] toast must not overlap agents toolbar`)
        assert.equal(tList.overlapsTabbar, false, `[${theme} ${lang} 390] toast must not overlap mobile tabbar`)
        assert.equal(Math.round(tList.link.height), Math.round(tList.action.height), `[${theme} ${lang} 390] toast link & action heights match`)

        const tb = await evalJson(`window.__measurePhoneToolbar(${JSON.stringify(lang)})`)
        assert.ok(tb.scrollW <= tb.clientW + 1, `[${theme} ${lang} 390] phone toolbar no horizontal overflow`)
        const top0 = tb.items[0].top
        for (let i = 1; i < tb.items.length; i++) {
          assert.ok(Math.abs(tb.items[i].top - top0) <= 2, `[${theme} ${lang} 390] toolbar item ${i} wrapped onto another row`)
        }
        assert.ok(tb.items[0].width >= 100, `[${theme} ${lang} 390] search input width >= 100 (got ${tb.items[0].width})`)
      }

      const vPhone = await evalJson(`window.__measureVersionGrid(false)`)
      assert.ok(vPhone.versionCardWidth >= vPhone.gridWidth - 2, `[${theme} 390] version card spans full row`)
      assert.equal(vPhone.versionLines, 1, `[${theme} 390] version text fits on one line`)
      assert.equal(vPhone.cardHeights[1], vPhone.cardHeights[2], `[${theme} 390] row 2 status cards equal height`)
      assert.equal(vPhone.cardHeights[3], vPhone.cardHeights[4], `[${theme} 390] row 3 status cards equal height`)

      const dir = await evalJson(`window.__measureDirInput()`)
      assert.equal(dir.dirInputH, dir.selectH, `[${theme} 390] Directory input height (${dir.dirInputH}) must equal other inputs (${dir.selectH})`)

      const heads = await evalJson(`window.__measureEnHeads()`)
      assert.equal(heads.keysH1Lines, 1, `[${theme} 390 en] Keys h1 must not break mid-word`)
      assert.ok(heads.keysH1Rect.width >= 40, `[${theme} 390 en] Keys h1 must not be crushed`)
      assert.ok(Math.abs(heads.keysH1Rect.top - heads.keysActsRect.top) <= 12, `[${theme} 390 en] Keys head stays on one row`)
      assert.equal(heads.usersH1Lines, 1, `[${theme} 390 en] Users h1 stays on one line`)
      assert.ok(heads.usersHeadHeight <= 56, `[${theme} 390 en] Users page-head does not wrap to 2 rows (got ${heads.usersHeadHeight})`)

      const mlPhone = await evalJson(`window.__measureMediumAndLight()`)
      assert.ok(mlPhone.barDeltaLeft <= 1.5 && mlPhone.barDeltaRight <= 1.5, `[${theme} 390] subscription bars align start and end`)
      assert.equal(mlPhone.navLabelLines, 1, `[${theme} 390 en] Sessions & connections does not wrap`)
      assert.ok(mlPhone.navSumTop >= mlPhone.navLabelBottom - 1, `[${theme} 390 en] nav summary sits cleanly below label`)
      assert.equal(mlPhone.navSumOverflow, false, `[${theme} 390 en] nav summary not truncated`)
      assert.ok(mlPhone.hintChevCenterDelta <= 2, `[${theme} 390] setting-link chevron vertically centered`)
      for (const ch of mlPhone.chips) {
        assert.equal(ch.lines, 1, `[${theme} 390] webhook preset chip text does not wrap`)
        assert.equal(ch.h, mlPhone.chips[0].h, `[${theme} 390] webhook preset chips have equal height`)
      }

      // --- Tablet 820x1180 (touch) ---
      await setViewport(820, 1180, true)
      for (const lang of ['zh-CN', 'en']) {
        const tChat = await evalJson(`window.__measureToast(${JSON.stringify(lang)}, 'chat')`)
        assert.ok(tChat.msgLines === 1 || tChat.msg.width >= 220, `[${theme} ${lang} 820] toast msg width >= 220 (got ${tChat.msg.width})`)
        assert.ok(tChat.msgLines <= (lang === 'en' ? 2 : 1), `[${theme} ${lang} 820] toast msg lines (got ${tChat.msgLines})`)
        assert.equal(tChat.overlapsConvoBar, false, `[${theme} ${lang} 820] toast must not overlap chat header`)
      }
      const vTab = await evalJson(`window.__measureVersionGrid(true)`)
      assert.ok(vTab.versionCardWidth >= vTab.gridWidth - 2, `[${theme} 820] modal version card spans full row`)
      assert.equal(vTab.versionLines, 1, `[${theme} 820] modal version text fits on one line`)
      const mlTab = await evalJson(`window.__measureMediumAndLight()`)
      assert.ok(mlTab.saveBtnWidth <= 190, `[${theme} 820] tablet Save button capped (got ${mlTab.saveBtnWidth})`)

      // --- Desktop 1024x768 (mouse) ---
      await setViewport(1024, 768, false)
      const ml1024 = await evalJson(`window.__measureMediumAndLight()`)
      assert.equal(ml1024.ipOverflow, false, `[${theme} 1024] audit IP 192.168.100.101 not truncated`)
      assert.equal(ml1024.roleOverflow, false, `[${theme} 1024] Administrator role not truncated`)

      // --- Desktop 1440x900 (mouse) ---
      await setViewport(1440, 900, false)
      for (const lang of ['zh-CN', 'en']) {
        const tChat = await evalJson(`window.__measureToast(${JSON.stringify(lang)}, 'chat')`)
        assert.ok(tChat.msgLines === 1 || tChat.msg.width >= 220, `[${theme} ${lang} 1440] toast msg width >= 220 (got ${tChat.msg.width})`)
        assert.ok(tChat.msgLines <= (lang === 'en' ? 2 : 1), `[${theme} ${lang} 1440] toast msg lines (got ${tChat.msgLines})`)
        assert.equal(tChat.overlapsConvoBar, false, `[${theme} ${lang} 1440] toast must not overlap chat header`)
      }
      const vDesk = await evalJson(`window.__measureVersionGrid(false)`)
      assert.ok(vDesk.versionCardWidth >= vDesk.gridWidth - 2, `[${theme} 1440] desktop version card spans full row`)
      assert.equal(vDesk.versionLines, 1, `[${theme} 1440] desktop version fits on one line`)
      const mlDesk = await evalJson(`window.__measureMediumAndLight()`)
      assert.ok(Math.abs(mlDesk.formLeftMargin - mlDesk.formRightMargin) <= 2, `[${theme} 1440] page-form centered (${mlDesk.formLeftMargin} vs ${mlDesk.formRightMargin})`)
      assert.ok(mlDesk.cardHeightDelta <= 1, `[${theme} 1440] subscription row cards equal height`)
      assert.equal(mlDesk.ipOverflow, false, `[${theme} 1440] audit IP not truncated`)
      assert.equal(mlDesk.roleOverflow, false, `[${theme} 1440] Administrator role not truncated`)
    }

    ws.close()
  } finally {
    proc.kill('SIGKILL')
    server.close()
  }
}

const bin = findChromium()
if (bin && typeof WebSocket === 'function') {
  await runBrowserChecks(bin)
  console.log('uipolish browser geometry checks: passed (390/820/1024/1440 x light/dark x zh/en)')
} else {
  console.log('uipolish browser geometry checks: skipped (no headless Chromium available)')
}
console.log('uipolish-layout: all tests passed')
