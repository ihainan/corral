import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { createServer as createViteServer } from 'vite'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

// ============================================================================
// 1. Unit tests for version/commit formatting & source contracts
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
  const { formatVersionInfo, formatVersionWithCommit } = await import(toDataUrl(transpile(pageTextSrc)))

  assert.deepEqual(
    formatVersionInfo('v0.2.0-workbench-20261213-115350-a7447430', 'a7447430'),
    {
      display: 'v0.2.0-workbench-20261213-115350-a7447430',
      copy: 'v0.2.0-workbench-20261213-115350-a7447430',
      fullCommit: null,
    },
    'must not duplicate commit already embedded in full in version',
  )
  assert.deepEqual(
    formatVersionInfo('v0.2.0-workbench-20261213-115350-56f2206b', '56f2206b9230'),
    {
      display: 'v0.2.0-workbench-20261213-115350-56f2206b',
      copy: 'v0.2.0-workbench-20261213-115350-56f2206b (56f2206b9230)',
      fullCommit: '56f2206b9230',
    },
    'must preserve longer build commit in copy and fullCommit without duplicating display',
  )
  assert.deepEqual(
    formatVersionInfo('v0.2.0', 'a7447430'),
    {
      display: 'v0.2.0 (a7447430)',
      copy: 'v0.2.0 (a7447430)',
      fullCommit: null,
    },
    'must append commit when version does not include it',
  )
  assert.equal(formatVersionWithCommit('v0.2.0', 'unknown'), 'v0.2.0')
  assert.equal(formatVersionWithCommit('', ''), 'dev')

  const adminSysSrc = readSrc('../src/pages/AdminSystemSettings.tsx')
  const settingsSrc = readSrc('../src/pages/Settings.tsx')
  const hostsSrc = readSrc('../src/pages/Hosts.tsx')
  const keysSrc = readSrc('../src/pages/Keys.tsx')
  const subsSrc = readSrc('../src/pages/Subscriptions.tsx')
  const customKeysSrc = readSrc('../src/pages/CustomKeys.tsx')
  const uiSrc = readSrc('../src/components/ui.tsx')
  const i18nSrc = readSrc('../src/i18n.ts')

  // SystemStatusPanel and Settings About use formatVersionInfo and preserve fullCommit.
  assert.match(adminSysSrc, /formatVersionInfo\(status\.version,\s*status\.commit\)/)
  assert.match(adminSysSrc, /admin-sys-stat-sub/)
  assert.match(settingsSrc, /formatVersionInfo\(boot\?\.version,\s*boot\?\.commit\)/)
  assert.match(settingsSrc, /const versionText = versionInfo\.copy/)
  assert.match(settingsSrc, /<CopyButton text=\{versionText\}/)

  // Settings modal gating is width-only (>= 820px), not gated on pointer: fine or !isCoarse().
  assert.match(settingsSrc, /const DESKTOP_SETTINGS_MQ = '\(min-width: 820px\)'/)
  assert.doesNotMatch(settingsSrc, /!isCoarse\(\)\s*&&\s*window\.matchMedia\(DESKTOP_SETTINGS_MQ\)/)
  assert.match(settingsSrc, /data-touch-nofocus/)
  assert.match(settingsSrc, /vv\?\.addEventListener\('resize', ensureFocusedVisible\)/)

  // ToastProvider observes visualViewport and ResizeObserver.
  assert.match(uiSrc, /vv\?\.addEventListener\('resize', schedule\)/)
  assert.match(uiSrc, /vv\?\.addEventListener\('scroll', schedule\)/)
  assert.match(uiSrc, /new ResizeObserver\(schedule\)/)

  // M7: Settings.tsx uses BackButton (ChevronLeft), not ArrowLeft.
  assert.doesNotMatch(settingsSrc, /<ArrowLeft\b/)
  assert.match(settingsSrc, /<BackButton\b/)

  // M8: Settings subpages do not repeat the page heading.
  assert.doesNotMatch(readSrc('../src/pages/AccessTokens.tsx'), /<h2>\{t\('tokens\.title'\)\}<\/h2>/)
  assert.doesNotMatch(customKeysSrc, /<h2>\{t\('keybar\.customizeTitle'\)\}<\/h2>/)
  assert.match(settingsSrc, /<SubscriptionsSection via=\{props\.subscriptionsVia\} heading=\{false\} \/>/)

  // A2: Phone metadata copies on Hosts & Keys are NOT aria-hidden.
  assert.doesNotMatch(hostsSrc, /hosts-row-meta-sub[^>]*aria-hidden="true"/)
  assert.doesNotMatch(keysSrc, /hosts-row-meta-sub[^>]*aria-hidden="true"/)
  // A8: Keys CopyKey has dedicated class for phone hiding.
  assert.match(keysSrc, /keys-row-copy/)

  // A3: Subscriptions renders labeled cooldown tag only while cooling down.
  assert.match(subsSrc, /refreshBtn\.labelKind === 'cooldown'[\s\S]*?subs-cooldown-tag[\s\S]*?formatRefreshWaitButton/)

  // A9: CustomKeys arrow icon buttons use localized i18n keys in both zh-CN and en.
  assert.match(customKeysSrc, /t\('keybar\.arrowUp'\)/)
  assert.match(customKeysSrc, /t\('keybar\.arrowDown'\)/)
  assert.match(customKeysSrc, /t\('keybar\.arrowLeft'\)/)
  assert.match(customKeysSrc, /t\('keybar\.arrowRight'\)/)
  for (const key of ['keybar.arrowUp', 'keybar.arrowDown', 'keybar.arrowLeft', 'keybar.arrowRight', 'settings.about.fullCommit']) {
    const matches = i18nSrc.match(new RegExp(`'${key.replace(/\./g, '\\.')}':`, 'g')) ?? []
    assert.equal(matches.length, 2, `i18n key ${key} must exist in both zh-CN and en`)
  }
}

// ============================================================================
// 2. Real headless Chromium geometry + live app checks (390, 820, 1024, 1180, 1440)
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

function createMockApiPlugin() {
  const nowSec = Math.floor(Date.now() / 1000)
  const me = {
    id: 1,
    username: 'admin',
    display_name: 'Admin User',
    role: 'admin',
    has_password: true,
    totp: true,
    must_change_password: false,
    mfa_required: false,
  }
  const bootstrap = {
    version: 'v0.2.0-workbench-20261213-115350-56f2206b',
    commit: '56f2206b9230',
    setup_needed: false,
    user: me,
    recordings: true,
    local_login: 'all',
    default_language: 'en',
  }
  const hosts = Array.from({ length: 18 }, (_, i) => ({
    id: i + 1,
    name: `prod-server-${String(i + 1).padStart(2, '0')}`,
    address: `10.0.0.${i + 10}`,
    port: 22,
    username: 'deploy',
    auth: 'key',
    credential_id: 1,
    host_key_trusted: true,
    last_connected_at: nowSec - 600,
  }))
  const sysSettings = {
    items: [
      { key: 'recording_days', group: 'storage', value: '30', default: '30', source: 'default', locked: false, kind: 'int' },
      { key: 'max_sessions_per_user', group: 'sessions', value: '20', default: '20', source: 'default', locked: false, kind: 'int' },
    ],
    status: {
      version: bootstrap.version,
      commit: bootstrap.commit,
      uptime_seconds: 1440,
      data_dir_bytes: 380 * 1024 * 1024,
      recordings_dir_bytes: 369 * 1024 * 1024,
      online_sessions: 4,
      corrald_enabled: true,
      corrald_available: true,
    },
    security_policy: {
      require_totp: false,
      forbid_saved_password: false,
      current_admin_can_require_totp: true,
      users_without_totp: 0,
      login_idle_timeout_seconds: 86400,
      login_max_age_seconds: 604800,
    },
  }
  const sendJson = (res, data) => {
    res.statusCode = 200
    res.setHeader('Content-Type', 'application/json; charset=utf-8')
    res.end(JSON.stringify(data))
  }
  return {
    name: 'corral-uipolish-mock-api',
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const url = new URL(req.url || '/', 'http://127.0.0.1')
        const p = url.pathname
        if (!p.startsWith('/api/')) return next()
        if (p === '/api/bootstrap') return sendJson(res, bootstrap)
        if (p === '/api/me') return sendJson(res, me)
        if (p === '/api/me/settings') return sendJson(res, { seq: 1, prefs: { lang: 'en', onboardingDismissed: true } })
        if (p === '/api/me/tokens') return sendJson(res, [])
        if (p === '/api/hosts') return sendJson(res, hosts)
        if (p === '/api/shared') return sendJson(res, [])
        if (p === '/api/sessions')
          return sendJson(res, [
            {
              id: 'sess-1',
              host_id: 1,
              host_name: 'prod-server-01',
              state: 'running',
              persistence: 'herdr',
              mux_session: 'default',
              created_at: nowSec - 300,
              viewers: 1,
              cols: 120,
              rows: 40,
              title: 'corral',
              meta: {
                t: 'herdr',
                session: 'default',
                version: '0.1.0',
                waiting: 1,
                workspaces: [
                  {
                    id: 'ws-1',
                    label: 'corral',
                    number: 1,
                    status: 'active',
                    focused: true,
                    agents: [
                      {
                        pane_id: 'pane-1',
                        agent: 'claude',
                        status: 'blocked',
                        title: 'Fix mobile toast layout',
                        cwd: '/srv/corral',
                        since: Date.now() - 15000,
                      },
                      {
                        pane_id: 'pane-2',
                        agent: 'codex',
                        status: 'running',
                        title: 'Run geometry checks',
                        cwd: '/srv/corral',
                        since: Date.now() - 5000,
                      },
                    ],
                  },
                ],
              },
            },
          ])
        if (p === '/api/credentials') return sendJson(res, [{ id: 1, name: 'ops-key', public_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey', fingerprint: 'SHA256:abcdef123456', created_at: nowSec - 7200 }])
        if (p === '/api/push') return sendJson(res, { enabled: false, devices: [] })
        if (p === '/api/subscriptions') return sendJson(res, { items: [], server_time: nowSec, cooldown_seconds: 300 })
        if (p === '/api/admin/settings') return sendJson(res, sysSettings)
        if (p === '/api/translate/config') return sendJson(res, { enabled: false, mode: 'translate', source: 'system', has_system_default: false })
        if (p === '/api/speech/config') return sendJson(res, { enabled: false, source: 'system', has_system_default: false })
        if (p === '/api/corrald/hints') return sendJson(res, { hints: [] })
        return sendJson(res, {})
      })
    },
  }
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
        '<nav class="tabbar agents-phone-tabbar" style="height:49px;"></nav>' +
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
      '<div class="admin-sys-stat admin-sys-stat-version"><dt>版本与提交</dt><dd class="mono"><span>v0.2.0-workbench-20261213-115350-56f2206b</span></dd></div>' +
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
  const verSpan = cards[0].querySelector('dd > span');
  return {
    gridWidth: rect(grid).width,
    versionCardWidth: rect(cards[0]).width,
    versionLines: linesOf(verSpan),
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

window.__measureHostInstallAndRows = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="page page-form" id="host-edit-page">' +
      '<div class="field">' +
        '<div class="key-acts" id="install-acts">' +
          '<button type="button" id="h-key-install" class="btn">' + SVG_SM + 'Install public key with password</button>' +
        '</div>' +
      '</div>' +
      '<ul class="hosts-list">' +
        '<li class="hosts-item keys-item">' +
          '<div class="hosts-row-shell keys-row-shell">' +
            '<span class="hosts-row-body">' +
              '<span class="hosts-row-title">production-deploy-key</span>' +
              '<span class="hosts-row-sub keys-row-sub">SHA256:abcdef123456 · 2 hosts</span>' +
              '<span class="hosts-row-meta-sub" id="key-meta-sub">2h ago</span>' +
            '</span>' +
            '<span class="hosts-row-trail keys-row-trail">' +
              '<span class="hosts-row-meta" id="key-meta-trail">2h ago</span>' +
              '<button type="button" class="icon-btn hosts-row-more keys-row-copy" id="key-copy-inline">' + SVG_SM + '</button>' +
              '<button type="button" class="icon-btn hosts-row-more" id="key-more-btn">' + SVG_SM + '</button>' +
            '</span>' +
          '</div>' +
        '</li>' +
      '</ul>' +
    '</main>';
  const acts = document.getElementById('install-acts');
  const btn = document.getElementById('h-key-install');
  const actsR = rect(acts);
  const btnR = rect(btn);
  const metaSub = document.getElementById('key-meta-sub');
  const metaTrail = document.getElementById('key-meta-trail');
  const copyInline = document.getElementById('key-copy-inline');
  const moreBtn = document.getElementById('key-more-btn');
  return {
    actsWidth: Math.round(actsR.width),
    btnWidth: Math.round(btnR.width),
    btnRight: btnR.right,
    actsRight: actsR.right,
    btnOverflow: btn.scrollWidth > btn.clientWidth + 1,
    metaSubVisible: getComputedStyle(metaSub).display !== 'none',
    metaTrailVisible: getComputedStyle(metaTrail).display !== 'none',
    copyInlineVisible: getComputedStyle(copyInline).display !== 'none',
    moreVisible: getComputedStyle(moreBtn).display !== 'none',
  };
};

window.__measureSubscriptionsEn = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="page page-form page-subscriptions">' +
      '<section class="subs-section">' +
        '<div class="subs-list">' +
          '<article class="subs-card" id="sub-card-1">' +
            '<header class="subs-card-head">' +
              '<div class="subs-card-top">' +
                '<div class="subs-id"><span class="subs-provider">Claude Code</span><span class="subs-plan">Max</span></div>' +
                '<div class="subs-card-right">' +
                  '<span class="subs-head-meta">dev-1 · just now</span>' +
                  '<div class="subs-act">' +
                    '<span class="subs-cooldown-tag tnum" id="cd-tag">Wait 4m 12s</span>' +
                    '<button type="button" class="icon-btn subs-refresh-btn" disabled>' + SVG_SM + '</button>' +
                  '</div>' +
                '</div>' +
              '</div>' +
            '</header>' +
            '<div class="subs-windows">' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">5h</span><div class="subs-bar" id="sb1"></div><span class="subs-win-val tnum">42% · 2h 10m</span></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">Today</span><div class="subs-bar" id="sb2"></div><span class="subs-win-val tnum">30% · 12h</span></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">This week</span><div class="subs-bar" id="sb3"></div><span class="subs-win-val tnum">87% · 10h 39m</span></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">This month</span><div class="subs-bar" id="sb4"></div><span class="subs-win-val tnum">65% · 14d</span></div></div>' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">Credits</span><div class="subs-bar" id="sb5"></div><span class="subs-win-val tnum">$12.50</span></div></div>' +
              '<div class="subs-scoped-list">' +
                '<div class="subs-win is-scoped"><div class="subs-win-row"><span class="subs-win-name">Sonnet</span><div class="subs-bar is-scoped" id="sb6"></div><span class="subs-win-val tnum">18%</span></div></div>' +
                '<div class="subs-win is-scoped"><div class="subs-win-row"><span class="subs-win-name">Opus 4.5</span><div class="subs-bar is-scoped" id="sb7"></div><span class="subs-win-val tnum">5%</span></div></div>' +
              '</div>' +
            '</div>' +
          '</article>' +
          '<article class="subs-card" id="sub-card-2">' +
            '<div class="subs-windows">' +
              '<div class="subs-win"><div class="subs-win-row"><span class="subs-win-name">This week</span><div class="subs-bar"></div><span class="subs-win-val tnum">14% · 5d 23h</span></div></div>' +
            '</div>' +
          '</article>' +
        '</div>' +
      '</section>' +
    '</main>';
  const card = document.getElementById('sub-card-1');
  const cardR = rect(card);
  const cdTag = document.getElementById('cd-tag');
  const cdR = rect(cdTag);
  const labels = [...card.querySelectorAll('.subs-win-name')].map((el) => ({
    text: el.textContent,
    overflow: el.scrollWidth > el.clientWidth + 1,
    width: Math.round(el.getBoundingClientRect().width),
  }));
  const bars = ['sb1', 'sb2', 'sb3', 'sb4', 'sb5', 'sb6', 'sb7'].map((id) => rect(document.getElementById(id)));
  const minLeft = Math.min(...bars.map((b) => b.left));
  const maxLeft = Math.max(...bars.map((b) => b.left));
  const minRight = Math.min(...bars.map((b) => b.right));
  const maxRight = Math.max(...bars.map((b) => b.right));
  const minBarW = Math.min(...bars.map((b) => b.width));
  return {
    labels,
    barDeltaLeft: maxLeft - minLeft,
    barDeltaRight: maxRight - minRight,
    minBarW,
    cdVisible: cdR.width > 30 && cdR.right <= cardR.right + 1,
    cdLines: linesOf(cdTag),
    cardHeightDelta: Math.abs(rect(card).height - rect(document.getElementById('sub-card-2')).height),
  };
};

window.__measureMediumAndLight = function() {
  document.documentElement.lang = 'en';
  document.documentElement.classList.remove('term-mode');
  document.body.innerHTML =
    '<main class="page page-form" id="form-page"><div class="page-head"><h1>Add host</h1></div>' +
      '<div class="form-actions"><button class="btn">Cancel</button><button class="btn">Test</button><button class="btn btn-primary">Save</button></div>' +
    '</main>' +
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

  // Also spin up an in-process Vite dev server with mocked /api/* routes so we can
  // verify the REAL React ToastProvider, Rail, AdminSettingsRedirect, and SettingsDialog
  // (soft keyboard visualViewport, split-pane drag ResizeObserver, tablet modal flows).
  const viteServer = await createViteServer({
    root: webDir,
    logLevel: 'silent',
    server: { host: '127.0.0.1', port: 0, strictPort: false },
    plugins: [createMockApiPlugin()],
  })
  await viteServer.listen()
  const viteAddr = viteServer.httpServer.address()
  const appBaseUrl = `http://127.0.0.1:${viteAddr.port}`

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
      const r = await cdp('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const setViewport = async (width, height, touch) => {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: touch ? 2 : 1,
        mobile: touch,
      })
      await cdp('Emulation.setTouchEmulationEnabled', touch ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      await cdp('Emulation.setEmulatedMedia', {
        features: touch
          ? [
              { name: 'pointer', value: 'coarse' },
              { name: 'any-pointer', value: 'coarse' },
              { name: 'hover', value: 'none' },
            ]
          : [
              { name: 'pointer', value: 'fine' },
              { name: 'any-pointer', value: 'fine' },
              { name: 'hover', value: 'hover' },
            ],
      })
    }
    const waitFor = async (jsCond, label, timeoutMs = 15000) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        if (await evalJson(`Boolean(${jsCond})`)) return
        await new Promise((r) => setTimeout(r, 40))
      }
      const diag = await evalJson(`({ href: location.href, cls: document.documentElement.className, html: document.body.innerHTML.slice(0, 500) })`).catch(() => null)
      throw new Error(`Timed out waiting for: ${label} (diag=${JSON.stringify(diag)})`)
    }

    await cdp('Page.enable')
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await new Promise((r) => setTimeout(r, 250))

    // ------------------------------------------------------------------------
    // Part 2A: CSS + DOM geometry across light & dark themes (390, 820, 1024, 1440)
    // ------------------------------------------------------------------------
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

      // A5 (Install public key with password inside its box) & A2/A8 (phone Keys single copy + visible meta-sub)
      const hostRowsPhone = await evalJson(`window.__measureHostInstallAndRows()`)
      assert.equal(hostRowsPhone.btnOverflow, false, `[${theme} 390 en] Install public key with password must not overflow its button box`)
      assert.ok(hostRowsPhone.btnRight <= hostRowsPhone.actsRight + 1, `[${theme} 390 en] Install button stays inside its container`)
      assert.ok(hostRowsPhone.btnWidth >= hostRowsPhone.actsWidth - 2, `[${theme} 390 en] Install button spans full row on phone`)
      assert.equal(hostRowsPhone.metaSubVisible, true, `[${theme} 390] phone row meta-sub is visible & accessible`)
      assert.equal(hostRowsPhone.metaTrailVisible, false, `[${theme} 390] phone row trail meta is hidden (no duplicate)`)
      assert.equal(hostRowsPhone.copyInlineVisible, false, `[${theme} 390] phone Keys hides duplicate inline copy button`)
      assert.equal(hostRowsPhone.moreVisible, true, `[${theme} 390] phone Keys keeps overflow menu button`)

      // A3 & A4: Subscriptions English labels not truncated at 390, bars aligned, cooldown visible
      const subs390 = await evalJson(`window.__measureSubscriptionsEn()`)
      for (const lbl of subs390.labels) {
        assert.equal(lbl.overflow, false, `[${theme} 390 en] subscription label "${lbl.text}" must not be truncated`)
      }
      assert.ok(subs390.barDeltaLeft <= 1.5 && subs390.barDeltaRight <= 1.5, `[${theme} 390 en] subscription bars align start & end (dL=${subs390.barDeltaLeft}, dR=${subs390.barDeltaRight})`)
      assert.ok(subs390.minBarW >= 40, `[${theme} 390 en] subscription bars keep >= 40px width (got ${subs390.minBarW})`)
      assert.equal(subs390.cdVisible, true, `[${theme} 390 en] cooldown tag visible inside card`)
      assert.equal(subs390.cdLines, 1, `[${theme} 390 en] cooldown tag stays single line`)

      const mlPhone = await evalJson(`window.__measureMediumAndLight()`)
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

      // A4: Subscriptions English labels not truncated at 820 (2-col grid) & bars aligned
      const subs820 = await evalJson(`window.__measureSubscriptionsEn()`)
      for (const lbl of subs820.labels) {
        assert.equal(lbl.overflow, false, `[${theme} 820 en] subscription label "${lbl.text}" must not be truncated`)
      }
      assert.ok(subs820.barDeltaLeft <= 1.5 && subs820.barDeltaRight <= 1.5, `[${theme} 820 en] subscription bars align start & end`)
      assert.ok(subs820.cardHeightDelta <= 1, `[${theme} 820 en] subscription row cards equal height`)

      // A2/A8 at 820: trail meta + inline copy visible, meta-sub hidden
      const hostRows820 = await evalJson(`window.__measureHostInstallAndRows()`)
      assert.equal(hostRows820.metaSubVisible, false, `[${theme} 820] wide row hides meta-sub (no duplicate)`)
      assert.equal(hostRows820.metaTrailVisible, true, `[${theme} 820] wide row shows trail meta`)
      assert.equal(hostRows820.copyInlineVisible, true, `[${theme} 820] wide Keys shows inline copy button`)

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
      assert.equal(mlDesk.ipOverflow, false, `[${theme} 1440] audit IP not truncated`)
      assert.equal(mlDesk.roleOverflow, false, `[${theme} 1440] Administrator role not truncated`)
    }

    // ------------------------------------------------------------------------
    // Part 2B: Live React app checks in headless Chromium
    //   1) Phone 390x844: real ToastProvider follows visualViewport soft keyboard
    //   2) Desktop 1440x900: real ToastProvider follows split-pane drag (ResizeObserver)
    //   3) Tablet 820x1180 & 1180x820 (touch/coarse): real Settings modal opened
    //      from Rail & deep link (/admin/settings#storage), >= 44px hit areas,
    //      no page-behind scroll, soft keyboard visualViewport, rotation & split-view
    // ------------------------------------------------------------------------

    // (1) Phone 390x844 touch: real ToastProvider + visualViewport soft keyboard
    await setViewport(390, 844, true)
    await cdp('Page.navigate', { url: `${appBaseUrl}/agents` })
    await waitFor(`document.querySelector('.agents-phone') && document.querySelector('.agents-phone-tabbar')`, 'phone agents list')

    // Install a controllable visualViewport proxy on window before opening keyboard
    await evalJson(`(() => {
      const realVV = window.visualViewport;
      const listeners = { resize: new Set(), scroll: new Set() };
      const state = { height: window.innerHeight, width: window.innerWidth, offsetTop: 0, offsetLeft: 0, scale: 1 };
      const fakeVV = {
        get height() { return state.height; },
        get width() { return state.width; },
        get offsetTop() { return state.offsetTop; },
        get offsetLeft() { return state.offsetLeft; },
        get scale() { return state.scale; },
        addEventListener(type, fn) { listeners[type]?.add(fn); realVV?.addEventListener(type, fn); },
        removeEventListener(type, fn) { listeners[type]?.delete(fn); realVV?.removeEventListener(type, fn); },
      };
      Object.defineProperty(window, 'visualViewport', { configurable: true, get: () => fakeVV });
      window.__simVisualViewport = (h, offsetTop = 0) => {
        state.height = h;
        state.offsetTop = offsetTop;
        const root = document.querySelector('.term-root');
        if (root) {
          root.style.height = h + 'px';
          root.style.transform = offsetTop ? 'translateY(' + offsetTop + 'px)' : '';
        }
        document.documentElement.style.setProperty('--vv-h', h + 'px');
        document.documentElement.style.setProperty('--vv-top', offsetTop + 'px');
        document.documentElement.classList.toggle('kb-open', window.innerHeight - h > 120);
        for (const fn of [...listeners.resize]) fn(new Event('resize'));
      };
      // Trigger real UpdateNotice toast via VERSION_EVENT
      window.dispatchEvent(new CustomEvent('corral.gatewayVersion', { detail: 'v9.9.9-new' }));
    })()`)
    await waitFor(`document.querySelector('.toasts .toast')`, 'phone update toast')
    await new Promise((r) => setTimeout(r, 80))

    const beforeKb = await evalJson(`(() => {
      const t = document.querySelector('.toasts .toast').getBoundingClientRect();
      const tab = document.querySelector('.agents-phone-tabbar').getBoundingClientRect();
      return { toastBottom: t.bottom, tabTop: tab.top };
    })()`)
    assert.ok(beforeKb.toastBottom <= beforeKb.tabTop - 4, `[390] toast starts above tabbar (${beforeKb.toastBottom} <= ${beforeKb.tabTop})`)

    // Shrink visualViewport to 500px (344px soft keyboard)
    await evalJson(`window.__simVisualViewport(500, 0)`)
    await new Promise((r) => setTimeout(r, 120))
    const afterKb = await evalJson(`(() => {
      const t = document.querySelector('.toasts .toast').getBoundingClientRect();
      const tab = document.querySelector('.agents-phone-tabbar').getBoundingClientRect();
      return { toastTop: t.top, toastBottom: t.bottom, tabTop: tab.top };
    })()`)
    assert.ok(afterKb.tabTop <= 460, `[390 kb] tabbar moved up with visualViewport (${afterKb.tabTop})`)
    assert.ok(afterKb.toastBottom <= afterKb.tabTop - 4, `[390 kb] toast moved above moved tabbar (${afterKb.toastBottom} <= ${afterKb.tabTop})`)
    assert.ok(afterKb.toastBottom < 500, `[390 kb] toast stays strictly above soft keyboard (${afterKb.toastBottom} < 500)`)
    assert.ok(afterKb.toastTop > 0, `[390 kb] toast remains inside viewport (${afterKb.toastTop} > 0)`)

    // (2) Desktop 1440x900 mouse: real ToastProvider ResizeObserver follows split-pane drag
    await setViewport(1440, 900, false)
    await cdp('Page.navigate', { url: `${appBaseUrl}/` })
    await waitFor(`document.querySelector('.wb-rail')`, 'desktop workbench rail')
    const splitRes = await evalJson(`(async () => {
      document.documentElement.classList.add('term-mode');
      const wrap = document.createElement('div');
      wrap.className = 'term-root light';
      wrap.id = 'test-split-root';
      wrap.style.cssText = 'position:fixed;inset:0;z-index:50;display:flex;background:var(--bg);';
      wrap.innerHTML =
        '<div class="agent-groups is-split" style="--split-pct:35%;display:flex;width:100%;height:100%;">' +
          '<div class="agent-group" style="flex:0 0 var(--split-pct);display:flex;flex-direction:column;min-width:0;">' +
            '<div class="convo-bar" style="height:44px;flex:none;"></div>' +
            '<div class="convo-body" style="flex:1;min-height:0;"></div>' +
          '</div>' +
          '<div class="agent-group" style="flex:1 1 0;min-width:0;"></div>' +
        '</div>';
      document.body.appendChild(wrap);
      window.dispatchEvent(new CustomEvent('corral.gatewayVersion', { detail: 'v9.9.9-split' }));
      const waitFrames = () => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 40))));
      await waitFrames();
      const cb1 = wrap.querySelector('.convo-body').getBoundingClientRect();
      const t1 = document.querySelector('.toasts .toast').getBoundingClientRect();
      const c1 = t1.left + t1.width / 2;
      const expected1 = Math.max(Math.min(560, window.innerWidth - 24) / 2 + 12, cb1.left + cb1.width / 2);

      // Simulate split drag by mutating only inline --split-pct (no window.resize!)
      wrap.querySelector('.agent-groups').style.setProperty('--split-pct', '68%');
      await waitFrames();
      const cb2 = wrap.querySelector('.convo-body').getBoundingClientRect();
      const t2 = document.querySelector('.toasts .toast').getBoundingClientRect();
      const c2 = t2.left + t2.width / 2;
      const expected2 = cb2.left + cb2.width / 2;
      wrap.remove();
      document.documentElement.classList.remove('term-mode');
      return { cb1W: cb1.width, cb2W: cb2.width, c1, expected1, c2, expected2 };
    })()`)
    assert.ok(splitRes.cb2W - splitRes.cb1W > 200, `[1440 split] pane grew by >200px (${splitRes.cb1W} -> ${splitRes.cb2W})`)
    assert.ok(splitRes.c2 - splitRes.c1 > 100, `[1440 split] toast followed split drag (${splitRes.c1} -> ${splitRes.c2})`)
    assert.ok(Math.abs(splitRes.c2 - splitRes.expected2) <= 4, `[1440 split] toast re-centered over resized pane (${splitRes.c2} vs ${splitRes.expected2})`)

    // (3) Tablet Settings modal at 820x1180 AND 1180x820 with hasTouch / coarse pointer
    for (const [vw, vh, label] of [
      [820, 1180, 'tablet-portrait-820x1180'],
      [1180, 820, 'tablet-landscape-1180x820'],
    ]) {
      await setViewport(vw, vh, true)
      await cdp('Page.navigate', { url: `${appBaseUrl}/` })
      await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, `${label} rail settings icon`)

      // Scroll background page first so we can verify no page-behind scroll while modal is open
      await evalJson(`(() => {
        const content = document.getElementById('main-content');
        if (content) content.style.minHeight = '2400px';
        window.scrollTo(0, 140);
      })()`)
      const bgScrollBefore = await evalJson(`window.scrollY`)

      // Open Settings modal from the Rail icon
      await evalJson(`document.querySelector('.wb-rail a[href="/settings"]').click()`)
      await waitFor(`document.querySelector('.dialog.settings-modal')`, `${label} modal opened from rail`)
      await new Promise((r) => setTimeout(r, 80))

      const modalInfo = await evalJson(`(() => {
        const dlg = document.querySelector('.dialog.settings-modal');
        const overlay = dlg.closest('.overlay');
        const side = dlg.querySelector('.sm-side');
        const main = dlg.querySelector('.sm-main');
        const body = dlg.querySelector('.sm-body');
        const kbd = dlg.querySelector('.sm-search-kbd');
        const search = dlg.querySelector('.sm-search');
        const searchInput = dlg.querySelector('.sm-search input');
        const closeBtn = dlg.querySelector('.sm-close');
        const navItems = [...dlg.querySelectorAll('.sm-nav-item')];
        const hitBox = (el) => {
          const r = el.getBoundingClientRect();
          let w = r.width, h = r.height;
          for (const pseudo of ['::before', '::after']) {
            const ps = getComputedStyle(el, pseudo);
            if (ps.content && ps.content !== 'none') {
              const pw = parseFloat(ps.width);
              const ph = parseFloat(ps.height);
              if (Number.isFinite(pw) && pw > w) w = pw;
              if (Number.isFinite(ph) && ph > h) h = ph;
            }
          }
          return { w: Math.round(w), h: Math.round(h) };
        };
        const activeIsTextInput = document.activeElement && ['INPUT', 'TEXTAREA'].includes(document.activeElement.tagName);
        return {
          pathname: location.pathname,
          dlgRect: dlg.getBoundingClientRect().toJSON(),
          sideRect: side.getBoundingClientRect().toJSON(),
          mainRect: main.getBoundingClientRect().toJSON(),
          kbdHidden: !kbd || getComputedStyle(kbd).display === 'none',
          activeIsTextInput: !!activeIsTextInput,
          modalOpenClass: document.documentElement.classList.contains('modal-open'),
          htmlOverflow: getComputedStyle(document.documentElement).overflow,
          bodyOverflow: getComputedStyle(document.body).overflow,
          overlayOverscroll: getComputedStyle(overlay).overscrollBehavior,
          overlayTouchAction: getComputedStyle(overlay).touchAction,
          smBodyOverscroll: getComputedStyle(body).overscrollBehavior,
          searchHit: hitBox(search),
          searchFontPx: parseFloat(getComputedStyle(searchInput).fontSize),
          closeHit: hitBox(closeBtn),
          minNavHitH: Math.min(...navItems.map((el) => hitBox(el).h)),
          navCount: navItems.length,
        };
      })()`)

      assert.equal(modalInfo.pathname, '/', `[${label}] Rail settings opens modal without navigating away from /`)
      assert.ok(modalInfo.sideRect.right <= modalInfo.mainRect.left + 1, `[${label}] two-column layout: side beside main`)
      assert.equal(modalInfo.kbdHidden, true, `[${label}] keyboard-only Ctrl+F / ⌘F hint hidden on coarse pointer`)
      assert.equal(modalInfo.activeIsTextInput, false, `[${label}] opening modal on touch does not auto-focus text input`)
      assert.equal(modalInfo.modalOpenClass, true, `[${label}] html.modal-open locks background scroll`)
      assert.equal(modalInfo.htmlOverflow, 'hidden', `[${label}] html overflow hidden while modal open`)
      assert.equal(modalInfo.overlayOverscroll, 'contain', `[${label}] overlay prevents overscroll chaining`)
      assert.equal(modalInfo.overlayTouchAction, 'none', `[${label}] overlay blocks touch-drag scrolling page behind`)
      assert.equal(modalInfo.smBodyOverscroll, 'contain', `[${label}] modal body contains scrolling`)
      assert.ok(modalInfo.searchHit.h >= 44, `[${label}] search hit height >= 44 (got ${modalInfo.searchHit.h})`)
      assert.ok(modalInfo.searchFontPx >= 16, `[${label}] search input font >= 16px to prevent iOS zoom (got ${modalInfo.searchFontPx})`)
      assert.ok(modalInfo.closeHit.w >= 44 && modalInfo.closeHit.h >= 44, `[${label}] close button hit area >= 44x44 (got ${modalInfo.closeHit.w}x${modalInfo.closeHit.h})`)
      assert.ok(modalInfo.navCount >= 5 && modalInfo.minNavHitH >= 44, `[${label}] all left nav items >= 44px tall (min ${modalInfo.minNavHitH})`)

      // Switch to Account tab, verify controls >= 44px, internal scroll leaves window.scrollY untouched
      await evalJson(`(() => {
        const navs = [...document.querySelectorAll('.dialog.settings-modal .sm-nav-item')];
        const acct = navs.find((b) => /Account|账户/.test(b.textContent || ''));
        acct?.click();
      })()`)
      await waitFor(`document.querySelector('.dialog.settings-modal #s-display')`, `${label} Account display name input`)
      const acctChecks = await evalJson(`(() => {
        const body = document.querySelector('.dialog.settings-modal .sm-body');
        body.scrollTop = 60;
        const inp = document.getElementById('s-display');
        const btn = document.querySelector('.dialog.settings-modal .sm-body .btn');
        return {
          inputH: Math.round(inp.getBoundingClientRect().height),
          btnH: btn ? Math.round(btn.getBoundingClientRect().height) : 44,
          bgScrollAfter: window.scrollY,
        };
      })()`)
      assert.ok(acctChecks.inputH >= 44, `[${label}] settings text input height >= 44 (got ${acctChecks.inputH})`)
      assert.ok(acctChecks.btnH >= 44, `[${label}] settings button height >= 44 (got ${acctChecks.btnH})`)
      assert.equal(acctChecks.bgScrollAfter, bgScrollBefore, `[${label}] scrolling modal does not scroll background page`)

      // Soft keyboard inside Settings modal: shrink visualViewport.height so main.tsx
      // updates --vv-h / html.kb-open and SettingsWorkbench scrolls focused input into view.
      const kbCheck = await evalJson(`(async () => {
        const inp = document.getElementById('s-display');
        inp.focus();
        const kbH = 420;
        const vv = window.visualViewport;
        const hDesc = Object.getOwnPropertyDescriptor(vv, 'height');
        Object.defineProperty(vv, 'height', { configurable: true, get: () => kbH });
        vv.dispatchEvent(new Event('resize'));
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 60))));
        const dlgR = document.querySelector('.dialog.settings-modal').getBoundingClientRect();
        const bodyR = document.querySelector('.dialog.settings-modal .sm-body').getBoundingClientRect();
        const inpR = inp.getBoundingClientRect();
        const hasKbClass = document.documentElement.classList.contains('kb-open');
        const vvHVar = document.documentElement.style.getPropertyValue('--vv-h');
        if (hDesc) Object.defineProperty(vv, 'height', hDesc);
        else delete vv.height;
        vv.dispatchEvent(new Event('resize'));
        await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 30)));
        return { dlgBottom: dlgR.bottom, bodyBottom: bodyR.bottom, inpBottom: inpR.bottom, inpTop: inpR.top, kbH, hasKbClass, vvHVar };
      })()`)
      assert.equal(kbCheck.hasKbClass, true, `[${label} kb] main.tsx sets html.kb-open on visualViewport shrink`)
      assert.equal(kbCheck.vvHVar, '420px', `[${label} kb] main.tsx updates --vv-h to 420px`)
      assert.ok(kbCheck.dlgBottom <= kbCheck.kbH + 2, `[${label} kb] settings modal shrinks above keyboard (${kbCheck.dlgBottom} <= ${kbCheck.kbH})`)
      assert.ok(kbCheck.inpBottom <= kbCheck.bodyBottom + 2 && kbCheck.inpBottom <= kbCheck.kbH, `[${label} kb] focused input stays visible above keyboard (${kbCheck.inpBottom} <= ${kbCheck.kbH})`)

      // Close modal via close button -> returns to workspace at preserved scroll position
      await evalJson(`document.querySelector('.dialog.settings-modal .sm-close').click()`)
      await waitFor(`!document.querySelector('.dialog.settings-modal')`, `${label} modal closed`)
      assert.equal(await evalJson(`location.pathname`), '/', `[${label}] closing modal stays on /`)
      assert.equal(await evalJson(`window.scrollY`), bgScrollBefore, `[${label}] closing modal preserves background scroll position`)

      // Deep link (/admin/settings#storage) on tablet opens modal over / directly on Storage subpage
      await cdp('Page.navigate', { url: `${appBaseUrl}/admin/settings#storage` })
      await waitFor(`document.querySelector('.dialog.settings-modal .sm-sub-back')`, `${label} deep-link modal with subpage back`)
      const deepInfo = await evalJson(`(() => {
        const dlg = document.querySelector('.dialog.settings-modal');
        const back = dlg.querySelector('.sm-sub-back');
        const ps = getComputedStyle(back, '::after');
        const backW = Math.max(back.getBoundingClientRect().width, parseFloat(ps.width) || 0);
        const backH = Math.max(back.getBoundingClientRect().height, parseFloat(ps.height) || 0);
        return {
          pathname: location.pathname,
          crumb: dlg.querySelector('.sm-crumb')?.textContent || '',
          backW: Math.round(backW),
          backH: Math.round(backH),
        };
      })()`)
      assert.equal(deepInfo.pathname, '/', `[${label}] /admin/settings#storage redirects to / and opens modal`)
      assert.match(deepInfo.crumb, /Storage|存储/, `[${label}] deep link opens Storage subpage (got "${deepInfo.crumb}")`)
      assert.ok(deepInfo.backW >= 44 && deepInfo.backH >= 44, `[${label}] sub-back hit area >= 44x44 (got ${deepInfo.backW}x${deepInfo.backH})`)
    }

    // (4) Rotation (820x1180 -> 1180x820) & Split View (< 820px -> 500x820) preserve open modal + unsaved edits
    await setViewport(820, 1180, true)
    await cdp('Page.navigate', { url: `${appBaseUrl}/` })
    await waitFor(`document.querySelector('.wb-rail a[href="/settings"]')`, 'rotation rail')
    await evalJson(`document.querySelector('.wb-rail a[href="/settings"]').click()`)
    await waitFor(`document.querySelector('.dialog.settings-modal')`, 'rotation modal')
    await evalJson(`(() => {
      const navs = [...document.querySelectorAll('.dialog.settings-modal .sm-nav-item')];
      navs.find((b) => /Account|账户/.test(b.textContent || ''))?.click();
    })()`)
    await waitFor(`document.querySelector('.dialog.settings-modal #s-display')`, 'rotation display input')
    await evalJson(`(() => {
      const inp = document.getElementById('s-display');
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
      setter.call(inp, 'Unsaved Tablet Draft');
      inp.dispatchEvent(new Event('input', { bubbles: true }));
    })()`)

    // Rotate portrait -> landscape
    await setViewport(1180, 820, true)
    await new Promise((r) => setTimeout(r, 80))
    const afterRotate = await evalJson(`({
      modalOpen: !!document.querySelector('.dialog.settings-modal'),
      val: document.getElementById('s-display')?.value,
      pathname: location.pathname,
    })`)
    assert.equal(afterRotate.modalOpen, true, 'rotation keeps Settings modal open')
    assert.equal(afterRotate.val, 'Unsaved Tablet Draft', 'rotation preserves unsaved input')
    assert.equal(afterRotate.pathname, '/', 'rotation does not jump to /settings full page')

    // Narrow below 820px (iPad Split View 500x820)
    await setViewport(500, 820, true)
    await new Promise((r) => setTimeout(r, 80))
    const afterSplitView = await evalJson(`(() => {
      const dlg = document.querySelector('.dialog.settings-modal');
      const side = dlg?.querySelector('.sm-side');
      const main = dlg?.querySelector('.sm-main');
      return {
        modalOpen: !!dlg,
        val: document.getElementById('s-display')?.value,
        dlgW: dlg ? Math.round(dlg.getBoundingClientRect().width) : 0,
        stacked: side && main ? side.getBoundingClientRect().bottom <= main.getBoundingClientRect().top + 1 : false,
      };
    })()`)
    assert.equal(afterSplitView.modalOpen, true, 'split view (<820px) keeps open Settings modal until closed')
    assert.equal(afterSplitView.val, 'Unsaved Tablet Draft', 'split view (<820px) preserves unsaved input')
    assert.ok(afterSplitView.dlgW <= 500, `split view modal fits within 500px (got ${afterSplitView.dlgW})`)
    assert.equal(afterSplitView.stacked, true, 'split view modal collapses sidebar above main via container query')

    ws.close()
  } finally {
    proc.kill('SIGKILL')
    server.close()
    await viteServer.close()
  }
}

const bin = findChromium()
if (bin && typeof WebSocket === 'function') {
  await runBrowserChecks(bin)
  console.log('uipolish browser geometry & live modal checks: passed (390/500/820/1024/1180/1440 x light/dark x zh/en)')
} else {
  console.log('uipolish browser geometry checks: skipped (no headless Chromium available)')
}
console.log('uipolish-layout: all tests passed')
