import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { waitPageTarget } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const shotDir = process.env.ALMA3_SHOT_DIR || ''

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
  html, body { margin: 0; padding: 0; height: 100%; background: var(--bg); color: var(--fg); }
  .stage-bar { padding: 16px; display: flex; gap: 12px; align-items: center; }
</style>
<script>
function rect(el) {
  const r = el.getBoundingClientRect();
  return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
}
function hitBox(el) {
  const r = el.getBoundingClientRect();
  const a = getComputedStyle(el, '::after');
  if (!a || a.content === 'none' || a.display === 'none' || a.position !== 'absolute') {
    return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
  }
  const top = parseFloat(a.top) || 0;
  const bottom = parseFloat(a.bottom) || 0;
  const left = parseFloat(a.left) || 0;
  const right = parseFloat(a.right) || 0;
  return {
    left: r.left + left,
    right: r.right - right,
    top: r.top + top,
    bottom: r.bottom - bottom,
    width: Math.max(r.width, r.width - left - right),
    height: Math.max(r.height, r.height - top - bottom),
  };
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
  return 1;
}
function parseRgba(str) {
  const m = /rgba?\\(([\\d.]+),\\s*([\\d.]+),\\s*([\\d.]+)(?:,\\s*([\\d.]+))?\\)/.exec(str || '');
  if (!m) return null;
  return { r: +m[1], g: +m[2], b: +m[3], a: m[4] === undefined ? 1 : +m[4] };
}
function blendOver(fg, bg) {
  const a = fg.a;
  return { r: fg.r * a + bg.r * (1 - a), g: fg.g * a + bg.g * (1 - a), b: fg.b * a + bg.b * (1 - a), a: 1 };
}
function relLum(c) {
  const f = (v) => { const s = v / 255; return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4); };
  return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.0722 * f(c.b);
}
function contrastRatio(c1, c2) {
  const l1 = relLum(c1), l2 = relLum(c2);
  return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
}
function effectiveBg(el) {
  const chain = [];
  let cur = el;
  while (cur && cur.nodeType === 1) {
    const bg = parseRgba(getComputedStyle(cur).backgroundColor);
    if (bg && bg.a > 0) chain.push(bg);
    cur = cur.parentElement;
  }
  let acc = { r: 255, g: 255, b: 255, a: 1 };
  for (let i = chain.length - 1; i >= 0; i--) acc = blendOver(chain[i], acc);
  return acc;
}
function elementContrast(el) {
  const fg = parseRgba(getComputedStyle(el).color);
  const bg = effectiveBg(el);
  if (!fg) return 0;
  return contrastRatio(blendOver(fg, bg), bg);
}

window.__state = {
  open: false,
  targetIdx: 0,
  selectedId: 'claude',
  expandedInstall: null,
  launched: [],
  moreOpened: null,
  preflightErr: '',
  prevFocusEl: null,
  theme: 'light',
  lang: 'zh-CN',
  width: 1440,
};

const TARGETS = [
  { host: 'prod-gpu-cluster-east-us-01.internal.example.com', dir: '~/work/monorepo/services/payments-gateway-v3/internal/handlers' },
  { host: 'dev-box', dir: '~/api' },
];

function getItems(isZh) {
  return [
    { id: 'claude', digit: 1, name: 'Claude Code', installed: true, model: isZh ? 'anthropic/claude-opus-5-5-extended-20261201 · 高' : 'anthropic/claude-opus-5-5-extended-20261201 · High' },
    { id: 'codex', digit: 2, name: 'Codex', installed: true, model: 'gpt-6.3-astra · high' },
    { id: 'devin', digit: 3, name: 'Devin', installed: false, cmd: 'curl -fsSL https://cli.devin.ai/install.sh | bash' },
    { id: 'opencode', digit: 4, name: 'OpenCode', installed: false, cmd: 'curl -fsSL https://opencode.ai/install | bash' },
    { id: 'agy', digit: 5, name: 'Antigravity', installed: true, model: 'gemini-4-neon · high' },
    { id: 'terminal', digit: 6, name: isZh ? '终端' : 'Terminal', installed: true, model: '' },
  ];
}

function renderOverlay() {
  const s = window.__state;
  const isZh = s.lang === 'zh-CN';
  const phone = s.width < 600;
  document.documentElement.setAttribute('data-theme', s.theme);
  document.documentElement.lang = s.lang;

  let host = document.getElementById('overlay-mount');
  if (!host) {
    host = document.createElement('div');
    host.id = 'overlay-mount';
    document.body.appendChild(host);
  }
  if (!s.open) {
    host.innerHTML = '';
    return;
  }

  const tgt = TARGETS[s.targetIdx];
  const items = getItems(isZh);
  const notInstalledText = isZh ? '未安装 · 查看安装方法' : 'Not installed · View install guide';
  const moreText = isZh ? '更多选项…' : 'More options…';
  const titleText = isZh ? '新建智能体' : 'New agent';
  const inferredText = isZh ? '模型按配置文件推断' : 'Models inferred from config';

  host.innerHTML =
    '<div class="overlay' + (phone ? ' sheet-mode' : '') + '">' +
      '<div class="dialog quick-new" role="dialog" aria-modal="true" aria-label="' + titleText + '">' +
        '<div class="quick-new-shell">' +
          '<div class="quick-new-head">' +
            '<h2 class="quick-new-title">' + titleText + '</h2>' +
            '<div class="quick-new-target">' +
              '<button type="button" class="quick-new-nav" id="qn-prev" aria-label="prev">&lsaquo;</button>' +
              '<span class="quick-new-target-label">' +
                '<span class="quick-new-target-host">' + tgt.host + '</span>' +
                '<span class="quick-new-target-sep"> · </span>' +
                '<span class="quick-new-target-dir">' + tgt.dir + '</span>' +
              '</span>' +
              '<button type="button" class="quick-new-nav" id="qn-next" aria-label="next">&rsaquo;</button>' +
            '</div>' +
            (phone ? '<button type="button" class="quick-new-close" id="qn-close" aria-label="close">&times;</button>' : '') +
          '</div>' +
          (s.preflightErr
            ? '<div class="quick-new-alert" role="alert"><div class="quick-new-alert-body"><p>' + s.preflightErr + '</p></div></div>'
            : '') +
          '<div class="quick-new-list" id="qn-list" role="listbox" tabindex="0">' +
            items.map((it) => {
              const sel = s.selectedId === it.id;
              const exp = !it.installed && s.expandedInstall === it.id;
              return (
                '<div class="quick-new-item-wrap">' +
                  '<button type="button" role="option" data-id="' + it.id + '" aria-selected="' + sel + '"' + (!it.installed ? ' aria-disabled="true"' : '') +
                  ' class="quick-new-row' + (sel ? ' is-selected' : '') + (!it.installed ? ' is-uninstalled' : '') + '">' +
                    '<span class="quick-new-ic">●</span>' +
                    '<span class="quick-new-name">' + it.name + '</span>' +
                    '<span class="quick-new-meta">' +
                      (!it.installed
                        ? '<span class="quick-new-uninstalled">' + notInstalledText + '</span>'
                        : it.model ? '<span class="quick-new-model">' + it.model + '</span>' : '') +
                    '</span>' +
                    '<kbd class="quick-new-digit">' + it.digit + '</kbd>' +
                  '</button>' +
                  (exp
                    ? '<div class="quick-new-install" role="region">' +
                        '<p class="quick-new-install-msg">' + (isZh ? '这台主机上找不到 ' + it.id + ' 命令。安装方法：' : 'Command ' + it.id + ' was not found on this host. Install with:') + '</p>' +
                        '<div class="quick-new-install-cmd"><code>' + it.cmd + '</code><button type="button" class="btn btn-sm quick-new-copy">' + (isZh ? '复制' : 'Copy') + '</button></div>' +
                        '<p class="quick-new-install-note">' + (isZh ? 'Corral 不会自动安装软件，请在目标主机终端手动执行上述命令。' : 'Corral never installs software automatically. Run the command above on the target host.') + '</p>' +
                      '</div>'
                    : '') +
                '</div>'
              );
            }).join('') +
          '</div>' +
          '<div class="quick-new-foot">' +
            '<div class="quick-new-hints">' +
              (!phone
                ? '<span class="quick-new-hint"><kbd>↑↓</kbd> ' + (isZh ? '选择' : 'select') + '</span>' +
                  '<span class="quick-new-hint"><kbd>←→</kbd> ' + (isZh ? '切换主机或目录' : 'switch host/dir') + '</span>' +
                  '<span class="quick-new-hint"><kbd>↵</kbd> ' + (isZh ? '启动' : 'start') + '</span>' +
                  '<span class="quick-new-hint"><kbd>Esc</kbd> ' + (isZh ? '关闭' : 'close') + '</span>'
                : '') +
              '<span class="quick-new-inferred">' + inferredText + '</span>' +
            '</div>' +
            '<button type="button" class="quick-new-more" id="qn-more">' + moreText + '</button>' +
          '</div>' +
        '</div>' +
      '</div>' +
    '</div>';

  document.getElementById('qn-prev')?.addEventListener('click', () => {
    s.targetIdx = (s.targetIdx - 1 + TARGETS.length) % TARGETS.length;
    renderOverlay();
  });
  document.getElementById('qn-next')?.addEventListener('click', () => {
    s.targetIdx = (s.targetIdx + 1) % TARGETS.length;
    renderOverlay();
  });
  document.getElementById('qn-close')?.addEventListener('click', closeOverlay);
  document.getElementById('qn-more')?.addEventListener('click', () => {
    const tgtNow = TARGETS[s.targetIdx];
    s.moreOpened = { host: tgtNow.host, dir: tgtNow.dir, kind: s.selectedId === 'terminal' ? undefined : s.selectedId };
    closeOverlay();
  });
  host.querySelectorAll('.quick-new-row').forEach((btn) => {
    btn.addEventListener('click', () => activateItem(btn.getAttribute('data-id')));
  });
  document.getElementById('qn-list')?.focus();
}

function activateItem(id) {
  const s = window.__state;
  const items = getItems(s.lang === 'zh-CN');
  const it = items.find((x) => x.id === id);
  if (!it) return;
  s.selectedId = it.id;
  if (!it.installed) {
    s.expandedInstall = s.expandedInstall === it.id ? null : it.id;
    renderOverlay();
    return;
  }
  if (s.preflightErr) {
    renderOverlay();
    return;
  }
  s.launched.push({ id: it.id, target: TARGETS[s.targetIdx] });
  closeOverlay();
}

function openOverlay() {
  const s = window.__state;
  s.prevFocusEl = document.activeElement;
  s.open = true;
  renderOverlay();
}

function closeOverlay() {
  const s = window.__state;
  s.open = false;
  renderOverlay();
  if (s.prevFocusEl && typeof s.prevFocusEl.focus === 'function') {
    s.prevFocusEl.focus();
  }
}

window.addEventListener('keydown', (e) => {
  const s = window.__state;
  if (!s.open) {
    if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && e.code === 'KeyN') {
      e.preventDefault();
      openOverlay();
    }
    return;
  }
  if (e.key === 'Escape') {
    e.preventDefault();
    closeOverlay();
    return;
  }
  if (e.key === 'ArrowRight' || e.key === 'ArrowLeft') {
    e.preventDefault();
    s.targetIdx = (s.targetIdx + (e.key === 'ArrowRight' ? 1 : -1) + TARGETS.length) % TARGETS.length;
    renderOverlay();
    return;
  }
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    const items = getItems(s.lang === 'zh-CN');
    const idx = items.findIndex((x) => x.id === s.selectedId);
    s.selectedId = items[(idx + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length].id;
    renderOverlay();
    return;
  }
  if (/^[1-9]$/.test(e.key)) {
    const items = getItems(s.lang === 'zh-CN');
    const hit = items.find((x) => x.digit === Number(e.key));
    if (hit) {
      e.preventDefault();
      activateItem(hit.id);
    }
    return;
  }
  if (e.key === 'Enter') {
    e.preventDefault();
    activateItem(s.selectedId);
  }
});

window.__setup = function(theme, lang, width, opts) {
  const s = window.__state;
  s.theme = theme;
  s.lang = lang;
  s.width = width;
  s.targetIdx = opts?.targetIdx ?? 0;
  s.selectedId = opts?.selectedId ?? 'claude';
  s.expandedInstall = opts?.expandedInstall ?? null;
  s.preflightErr = opts?.preflightErr ?? '';
  s.launched = [];
  s.moreOpened = null;
  s.open = !!opts?.open;
  renderOverlay();
};

window.__measure = function() {
  const dlg = document.querySelector('.dialog.quick-new');
  if (!dlg) return { exists: false };
  const dlgR = rect(dlg);
  const rows = [...document.querySelectorAll('.quick-new-row')];
  const names = [...document.querySelectorAll('.quick-new-name')];
  const models = [...document.querySelectorAll('.quick-new-model')];
  const digits = [...document.querySelectorAll('.quick-new-digit')];
  const navs = [...document.querySelectorAll('.quick-new-nav')];
  const hostEl = document.querySelector('.quick-new-target-host');
  const dirEl = document.querySelector('.quick-new-target-dir');
  const alertEl = document.querySelector('.quick-new-alert');
  return {
    exists: true,
    viewportW: window.innerWidth,
    dlgRect: dlgR,
    dlgOverflowX: dlg.scrollWidth > dlg.clientWidth + 1,
    docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    rowCount: rows.length,
    minRowHeight: Math.min(...rows.map((r) => rect(r).height)),
    rowOverflows: rows.filter((r) => r.scrollWidth > r.clientWidth + 1).length,
    maxNameLines: Math.max(...names.map((n) => linesOf(n))),
    maxModelLines: models.length ? Math.max(...models.map((m) => linesOf(m))) : 0,
    digitsInside: digits.every((d) => rect(d).right <= dlgR.right + 1 && rect(d).width >= 20),
    navMinHit: navs.length ? Math.min(...navs.map((n) => Math.min(hitBox(n).width, hitBox(n).height))) : 0,
    hostLines: hostEl ? linesOf(hostEl) : 0,
    dirLines: dirEl ? linesOf(dirEl) : 0,
    nameContrast: names[0] ? elementContrast(names[0]) : 0,
    modelContrast: models[0] ? elementContrast(models[0]) : 0,
    alertContrast: alertEl ? elementContrast(alertEl) : null,
  };
};
</script>
</head>
<body>
  <div class="stage-bar">
    <button type="button" id="trigger-btn" class="btn btn-primary" onclick="openOverlay()">New agent</button>
  </div>
</body>
</html>`

  const server = http.createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(html)
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port
  const cacheBase = join(webDir, 'node_modules', '.cache', 'alma3-layout')
  mkdirSync(cacheBase, { recursive: true })
  const userDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const proc = spawn(
    bin,
    [
      '--headless',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      `http://127.0.0.1:${port}/`,
    ],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )

  let chromeStderr = ''
  let ws = null
  try {
    const devToolsWs = await new Promise((resolveWs, rejectWs) => {
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${chromeStderr}`)), 60000)
      proc.stderr.on('data', (chunk) => {
        chromeStderr = (chromeStderr + chunk.toString()).slice(-4096)
        const m = /DevTools listening on (ws:\/\/[^\s]+)/.exec(chromeStderr)
        if (m) {
          clearTimeout(timer)
          resolveWs(m[1])
        }
      })
      proc.on('exit', (code, sig) => {
        clearTimeout(timer)
        rejectWs(new Error(`Chromium exited early (code=${code} sig=${sig}): ${chromeStderr}`))
      })
    })
    const cdpPort = new URL(devToolsWs).port
    const pageTarget = await waitPageTarget(cdpPort, 20000)
    ws = new WebSocket(pageTarget.webSocketDebuggerUrl)
    await new Promise((resolveOpen, rejectOpen) => {
      ws.addEventListener('open', resolveOpen, { once: true })
      ws.addEventListener('error', (ev) => rejectOpen(new Error(`CDP WS open error: ${ev?.message ?? 'error'}`)), { once: true })
    })
    let msgId = 0
    const pending = new Map()
    ws.addEventListener('message', (ev) => {
      const data = JSON.parse(String(ev.data))
      if (data.id && pending.has(data.id)) {
        const { resolve: res, reject: rej } = pending.get(data.id)
        pending.delete(data.id)
        if (data.error) rej(new Error(data.error.message))
        else res(data.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = ++msgId
        pending.set(id, { resolve: res, reject: rej })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJS = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(r.exceptionDetails.text || 'JS error')
      return r.result.value
    }

    await cdp('Page.enable')
    await cdp('Runtime.enable')
    await evalJS(`new Promise(r => document.readyState === 'complete' ? r() : window.addEventListener('load', r, { once: true }))`)

    if (shotDir) mkdirSync(shotDir, { recursive: true })

    // A. Interactive flow checks on desktop 1440x900
    await cdp('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false })
    await evalJS(`window.__setup('light', 'zh-CN', 1440, { open: false }); document.getElementById('trigger-btn').focus();`)

    // 1. Open via Alt+N shortcut
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'n', code: 'KeyN', modifiers: 1 })
    assert.equal(await evalJS(`window.__state.open`), true, 'Alt+N should open overlay')

    // 2. Switch target via ArrowRight
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'ArrowRight', code: 'ArrowRight' })
    assert.equal(await evalJS(`window.__state.targetIdx`), 1, 'ArrowRight should switch host/dir target')

    // 3. Uninstalled item digit '3' (Devin) expands install guide and does NOT launch
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '3', code: 'Digit3' })
    assert.equal(await evalJS(`window.__state.launched.length`), 0, 'Uninstalled agent must NOT launch on digit press')
    assert.equal(await evalJS(`window.__state.expandedInstall`), 'devin', 'Uninstalled agent digit should expand install guide')

    // 4. Esc closes overlay and restores focus back to original trigger button
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape' })
    assert.equal(await evalJS(`window.__state.open`), false, 'Esc should close overlay')
    assert.equal(await evalJS(`document.activeElement?.id`), 'trigger-btn', 'Esc must restore focus to original trigger')

    // 5. Re-open, press digit '2' (Codex) -> launches immediately with current target
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'n', code: 'KeyN', modifiers: 1 })
    await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: '2', code: 'Digit2' })
    const launched = await evalJS(`window.__state.launched`)
    assert.equal(launched.length, 1, 'Digit 2 should launch installed Codex')
    assert.equal(launched[0].id, 'codex')
    assert.equal(launched[0].target.host, 'dev-box')

    // 6. Re-open, ArrowDown to Codex, click "More options…" -> passes selected host, dir, kind
    await evalJS(`window.__setup('light', 'zh-CN', 1440, { open: true, targetIdx: 1, selectedId: 'codex' });`)
    await evalJS(`document.getElementById('qn-more').click()`)
    const more = await evalJS(`window.__state.moreOpened`)
    assert.deepEqual(more, { host: 'dev-box', dir: '~/api', kind: 'codex' }, 'More options must carry over host, dir, and kind')

    // B. Matrix geometric & contrast checks: 390x844, 820x1180, 1440x900 x light/dark x zh-CN/en
    const viewports = [
      { name: 'mobile-390', width: 390, height: 844, mobile: true },
      { name: 'tablet-820', width: 820, height: 1180, mobile: true },
      { name: 'desktop-1440', width: 1440, height: 900, mobile: false },
    ]
    for (const vp of viewports) {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width: vp.width,
        height: vp.height,
        deviceScaleFactor: 1,
        mobile: vp.mobile,
      })
      for (const theme of ['light', 'dark']) {
        for (const lang of ['zh-CN', 'en']) {
          const preflightErr =
            lang === 'zh-CN' ? '目录 ~/work/monorepo/services/payments-gateway-v3 不存在。' : 'Directory ~/work/monorepo/services/payments-gateway-v3 does not exist.'
          await evalJS(
            `window.__setup(${JSON.stringify(theme)}, ${JSON.stringify(lang)}, ${vp.width}, { open: true, targetIdx: 0, selectedId: 'claude', expandedInstall: 'devin', preflightErr: ${JSON.stringify(preflightErr)} })`,
          )
          const m = await evalJS(`window.__measure()`)
          const tag = `${vp.name}/${theme}/${lang}`
          assert.equal(m.exists, true, `${tag}: dialog missing`)
          assert.equal(m.rowCount, 6, `${tag}: expected 6 rows`)
          assert.equal(m.dlgOverflowX, false, `${tag}: dialog horizontal overflow`)
          assert.equal(m.docOverflowX, false, `${tag}: document horizontal overflow`)
          assert.equal(m.rowOverflows, 0, `${tag}: row horizontal overflow`)
          assert.equal(m.maxNameLines, 1, `${tag}: agent name wrapped to multiple lines`)
          assert.equal(m.maxModelLines, 1, `${tag}: long model name wrapped instead of ellipsizing`)
          assert.equal(m.hostLines, 1, `${tag}: long host name wrapped`)
          assert.equal(m.dirLines, 1, `${tag}: long directory wrapped`)
          assert.equal(m.digitsInside, true, `${tag}: digit badge clipped or pushed out`)
          assert.ok(m.minRowHeight >= 44, `${tag}: row height ${m.minRowHeight} < 44px`)
          assert.ok(m.navMinHit >= 44, `${tag}: nav hit target ${m.navMinHit} < 44px`)
          assert.ok(m.nameContrast >= 4.5, `${tag}: name contrast ${m.nameContrast.toFixed(2)} < 4.5`)
          assert.ok(m.modelContrast >= 4.5, `${tag}: model contrast ${m.modelContrast.toFixed(2)} < 4.5`)
          assert.ok(m.alertContrast >= 4.0, `${tag}: alert contrast ${m.alertContrast?.toFixed(2)} < 4.0`)

          if (shotDir) {
            const shot = await cdp('Page.captureScreenshot', { format: 'png' })
            writeFileSync(join(shotDir, `alma3-${vp.name}-${theme}-${lang}.png`), Buffer.from(shot.data, 'base64'))
          }
        }
      }
    }

    console.log('alma3 layout & interaction checks (390/820/1440 x light/dark x zh-CN/en): ok')
  } finally {
    try { ws?.close() } catch {}
    try { proc.kill('SIGTERM') } catch {}
    await new Promise((r) => {
      const t = setTimeout(r, 1500)
      proc.once('exit', () => { clearTimeout(t); r() })
    })
    server.close()
    try { rmSync(userDataDir, { recursive: true, force: true }) } catch {}
  }
}

const bin = findChromium()
if (!bin || typeof WebSocket !== 'function') {
  console.log('SKIP alma3 layout checks: requires headless Chromium + global WebSocket (Node 22+ or --experimental-websocket)')
  process.exit(0)
}
await runBrowserChecks(bin)
