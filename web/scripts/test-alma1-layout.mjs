import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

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
  html, body { margin: 0; padding: 0; height: 100%; }
  .alma1-stage { width: 100%; min-height: 100vh; display: flex; flex-direction: column; background: var(--bg); color: var(--fg); }
  .alma1-sidebar { width: 100%; max-width: 340px; border-right: 1px solid var(--border); background: var(--surface); }
  .alma1-main { flex: 1; min-width: 0; display: flex; flex-direction: column; padding: 12px; gap: 12px; background: var(--bg); }
  .alma1-split { display: flex; width: 100%; min-height: 100vh; }
  .alma1-split.is-narrow { flex-direction: column; }
  .alma1-split.is-narrow .alma1-sidebar { max-width: 100%; border-right: 0; border-bottom: 1px solid var(--border); }
</style>
<script>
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
function parseRgba(str) {
  const m = /rgba?\\(([\\d.]+),\\s*([\\d.]+),\\s*([\\d.]+)(?:,\\s*([\\d.]+))?\\)/.exec(str || '');
  if (!m) return null;
  return { r: +m[1], g: +m[2], b: +m[3], a: m[4] === undefined ? 1 : +m[4] };
}
function blendOver(fg, bg) {
  const a = fg.a;
  return {
    r: fg.r * a + bg.r * (1 - a),
    g: fg.g * a + bg.g * (1 - a),
    b: fg.b * a + bg.b * (1 - a),
    a: 1,
  };
}
function relLum(c) {
  const f = (v) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  };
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
  for (let i = chain.length - 1; i >= 0; i--) {
    acc = blendOver(chain[i], acc);
  }
  return acc;
}
function elementContrast(el) {
  const fg = parseRgba(getComputedStyle(el).color);
  const bg = effectiveBg(el);
  if (!fg) return 0;
  return contrastRatio(blendOver(fg, bg), bg);
}

window.__renderAlma1 = function(theme, lang, width) {
  document.documentElement.setAttribute('data-theme', theme);
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  const isZh = lang === 'zh-CN';
  const narrow = width < 820;

  const reasons = isZh
    ? [
        { cls: 'is-blocked', label: '审批', title: 'fix-production-oauth-callback-and-cookie-rotation-pipeline', now: '请求运行 npm test -- --runInBand' },
        { cls: 'is-blocked', label: '提问', title: 'design-multi-tenant-billing-schema-migration', now: '请问本次迁移是否需要保留旧字段？' },
        { cls: '', label: '等你输入', title: 'investigate-slow-postgres-query-on-audit-logs', now: '等你输入下一步指示' },
        { cls: 'is-failed', label: '出错', title: 'sync-remote-corrald-binary-upgrade', now: '连接远程主机失败' },
      ]
    : [
        { cls: 'is-blocked', label: 'Approve', title: 'fix-production-oauth-callback-and-cookie-rotation-pipeline', now: 'Wants to run npm test -- --runInBand' },
        { cls: 'is-blocked', label: 'Question', title: 'design-multi-tenant-billing-schema-migration', now: 'Should the migration keep legacy columns?' },
        { cls: '', label: 'Your turn', title: 'investigate-slow-postgres-query-on-audit-logs', now: 'Waiting for your next instruction' },
        { cls: 'is-failed', label: 'Error', title: 'sync-remote-corrald-binary-upgrade', now: 'Remote host connection failed' },
      ];

  const allHostsLabel = isZh ? '全部主机' : 'All hosts';
  const waitingBanner = isZh ? '2 个智能体在等你' : '2 agents waiting';
  const waitingTitle = 'fix-production-oauth-callback-and-cookie-rotation-pipeline';
  const waitingJump = isZh ? '查看' : 'Jump';
  const sendingTag = isZh ? '正在发送…' : 'Sending…';
  const showAllLabel = isZh ? '显示全部（共 18 行）' : 'Show all (18 lines)';
  const timeoutErr = isZh ? '终端没有响应，请在终端中确认' : 'The terminal did not respond. Please confirm in the terminal.';
  const openTermLabel = isZh ? '打开终端' : 'Open terminal';
  const receiptLine = isZh ? '✓ 允许本次 · 刚刚 · alice' : '✓ Yes · just now · alice';
  const foldedCmd = Array.from({ length: 12 }, (_, i) => 'echo "step ' + (i + 1) + ' building production container image with long flags --platform=linux/amd64"').join('\\n');

  const rootCls = theme === 'dark' ? 'term-root dark' : 'term-root light';
  document.body.innerHTML =
    '<div class="' + rootCls + ' alma1-stage">' +
      '<div class="alma1-split' + (narrow ? ' is-narrow' : '') + '">' +
        '<aside class="alma1-sidebar">' +
          '<div class="convo-host-filters" role="tablist">' +
            '<button type="button" role="tab" aria-selected="true" tabindex="0" class="convo-host-chip is-on"><span class="convo-host-chip-name">' + allHostsLabel + '</span></button>' +
            '<button type="button" role="tab" aria-selected="false" tabindex="-1" aria-label="prod-gpu-cluster-east-01 (approval waiting)" class="convo-host-chip"><span class="convo-host-dot is-blocked"></span><span class="convo-host-chip-name">prod-gpu-cluster-east-01</span></button>' +
            '<button type="button" role="tab" aria-selected="false" tabindex="-1" aria-label="staging-worker-very-long-hostname-02 (unread result)" class="convo-host-chip"><span class="convo-host-dot is-done"></span><span class="convo-host-chip-name">staging-worker-very-long-hostname-02</span></button>' +
            '<button type="button" role="tab" aria-selected="false" tabindex="-1" class="convo-host-chip"><span class="convo-host-chip-name">dev-workstation-03</span></button>' +
          '</div>' +
          '<div class="convo-list">' +
            '<div class="convo-list-sec">' +
              '<div class="convo-list-h">' + (isZh ? '等你处理' : 'Needs you') + '</div>' +
              reasons.map((r, i) =>
                '<div class="convo-list-item">' +
                  '<button type="button" class="convo-list-row is-blocked' + (i === 0 ? ' is-cur' : '') + '">' +
                    '<span class="convo-list-text">' +
                      '<span class="convo-list-line">' +
                        '<span class="convo-list-title mux-name">' + r.title + '</span>' +
                        '<span class="convo-list-when">' +
                          '<span class="convo-list-sdot is-blocked" aria-hidden="true"></span>' +
                          '<span class="convo-list-reason ' + r.cls + '">' + r.label + '</span>' +
                        '</span>' +
                      '</span>' +
                      '<span class="convo-list-sub"><span class="convo-list-now">' + r.now + '</span></span>' +
                    '</span>' +
                  '</button>' +
                '</div>'
              ).join('') +
            '</div>' +
            '<div class="convo-list-sec">' +
              '<div class="convo-list-h">' + (isZh ? '空闲' : 'Idle') + '</div>' +
              '<div class="convo-list-item">' +
                '<button type="button" class="convo-list-row is-idle">' +
                  '<span class="convo-list-text">' +
                    '<span class="convo-list-line">' +
                      '<span class="convo-list-title mux-name">completed-unseen-deployment-check-long-title</span>' +
                      '<span class="convo-list-when">' +
                        '<span class="convo-list-sdot is-done" id="unread-sdot" aria-hidden="true"></span>' +
                        '<span class="convo-list-when-t">2m</span>' +
                      '</span>' +
                    '</span>' +
                    '<span class="convo-list-sub"><span class="convo-list-now">' + (isZh ? '已完成' : 'Done') + '</span></span>' +
                  '</span>' +
                '</button>' +
              '</div>' +
            '</div>' +
          '</div>' +
        '</aside>' +
        '<main class="alma1-main">' +
          '<button type="button" class="convo-other-waiting" id="waiting-banner">' +
            '<span class="convo-other-waiting-label">' + waitingBanner + '</span>' +
            '<span class="convo-other-waiting-title">' + waitingTitle + '</span>' +
            '<span class="convo-other-waiting-act">' + waitingJump + '</span>' +
          '</button>' +
          '<div class="convo-ask" id="card-sending">' +
            '<div class="convo-ask-head">Bash</div>' +
            '<div class="convo-ask-code-wrap">' +
              '<pre class="convo-pre convo-ask-block">' + foldedCmd + '</pre>' +
              '<button type="button" class="btn btn-sm convo-ask-act convo-ask-fold-btn" id="fold-btn">' + showAllLabel + '</button>' +
            '</div>' +
            '<div class="convo-ask-q">' + (isZh ? '是否允许执行此命令？' : 'Do you want to proceed?') + '</div>' +
            '<div class="convo-ask-opts">' +
              '<button type="button" class="convo-ask-opt is-cur is-sending" id="opt-sending">' +
                '<span class="convo-ask-k">1</span>' +
                '<span class="convo-ask-l">' + (isZh ? '允许本次运行并记录回执' : 'Yes, allow this command and record receipt') + '</span>' +
                '<span class="convo-ask-sending-tag" id="sending-tag">' + sendingTag + '</span>' +
              '</button>' +
              '<button type="button" class="convo-ask-opt" id="opt-deny">' +
                '<span class="convo-ask-k">2</span>' +
                '<span class="convo-ask-l">' + (isZh ? '拒绝' : 'No') + '</span>' +
              '</button>' +
            '</div>' +
          '</div>' +
          '<div class="convo-ask" id="card-timeout">' +
            '<div class="convo-ask-err" id="timeout-err">' + timeoutErr + '</div>' +
            '<div class="convo-ask-opts">' +
              '<button type="button" class="convo-ask-opt">' +
                '<span class="convo-ask-k">1</span>' +
                '<span class="convo-ask-l">' + (isZh ? '允许' : 'Yes') + '</span>' +
              '</button>' +
            '</div>' +
            '<div class="convo-ask-foot">' +
              '<button type="button" class="btn convo-ask-term-btn" id="open-term-btn">' + openTermLabel + '</button>' +
            '</div>' +
          '</div>' +
          '<div class="convo-ask-receipts" id="receipts-box">' +
            '<div class="convo-ask-receipt" id="receipt-row">' + receiptLine + '</div>' +
          '</div>' +
        '</main>' +
      '</div>' +
    '</div>';

  const chipsWrap = document.querySelector('.convo-host-filters');
  const chips = [...document.querySelectorAll('.convo-host-chip')];
  const chipHeights = chips.map((c) => Math.round(rect(c).height));
  const chipLines = chips.map((c) => linesOf(c.querySelector('.convo-host-chip-name') || c));
  const chipDots = [...document.querySelectorAll('.convo-host-dot')].map((d) => {
    const dr = rect(d);
    const pr = rect(d.parentElement);
    return { w: Math.round(dr.width), h: Math.round(dr.height), inside: dr.left >= pr.left && dr.right <= pr.right };
  });

  const reasonEls = [...document.querySelectorAll('.convo-list-reason')];
  const reasonMetrics = reasonEls.map((el) => {
    const r = rect(el);
    const rowR = rect(el.closest('.convo-list-row'));
    const titleR = rect(el.closest('.convo-list-line').querySelector('.convo-list-title'));
    return {
      text: el.textContent.trim(),
      lines: linesOf(el),
      w: Math.round(r.width),
      h: Math.round(r.height),
      insideRow: r.right <= rowR.right + 1 && r.left >= rowR.left - 1,
      overlapTitle: titleR.right > r.left + 1,
      contrast: Number(elementContrast(el).toFixed(2)),
    };
  });

  const banner = document.getElementById('waiting-banner');
  const bannerR = rect(banner);
  const mainR = rect(document.querySelector('.alma1-main'));

  const cardSending = document.getElementById('card-sending');
  const cardSendingR = rect(cardSending);
  const optSending = document.getElementById('opt-sending');
  const sendingTagEl = document.getElementById('sending-tag');
  const sendingLabelEl = optSending.querySelector('.convo-ask-l');
  const foldBtn = document.getElementById('fold-btn');
  const timeoutErrEl = document.getElementById('timeout-err');
  const openTermBtn = document.getElementById('open-term-btn');
  const receiptEl = document.getElementById('receipt-row');
  const unreadDot = document.getElementById('unread-sdot');

  return {
    docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    chipCount: chips.length,
    chipHeightSpread: Math.max(...chipHeights) - Math.min(...chipHeights),
    chipMaxLines: Math.max(...chipLines),
    chipsCanScrollX: chipsWrap.scrollWidth >= chipsWrap.clientWidth,
    chipDots,
    reasonMetrics,
    unreadDotSize: unreadDot ? { w: Math.round(rect(unreadDot).width), h: Math.round(rect(unreadDot).height) } : null,
    bannerInsideMain: bannerR.left >= mainR.left - 1 && bannerR.right <= mainR.right + 1,
    bannerContrast: Number(elementContrast(banner).toFixed(2)),
    cardOverflowX: cardSending.scrollWidth > cardSending.clientWidth + 1,
    sendingTagLines: linesOf(sendingTagEl),
    sendingTagInsideOpt: rect(sendingTagEl).right <= rect(optSending).right + 1,
    sendingTagOverlapLabel: rect(sendingLabelEl).right > rect(sendingTagEl).left + 1,
    sendingTagContrast: Number(elementContrast(sendingTagEl).toFixed(2)),
    foldBtnInsideCard: rect(foldBtn).right <= cardSendingR.right + 1,
    foldBtnContrast: Number(elementContrast(foldBtn).toFixed(2)),
    timeoutErrContrast: Number(elementContrast(timeoutErrEl).toFixed(2)),
    openTermInsideMain: rect(openTermBtn).right <= mainR.right + 1,
    receiptContrast: Number(elementContrast(receiptEl).toFixed(2)),
    receiptInsideMain: rect(receiptEl).right <= mainR.right + 1,
  };
};

window.__bench200RowsDom = function() {
  const host = document.createElement('div');
  host.className = 'term-root light convo-list';
  document.body.innerHTML = '';
  document.body.appendChild(host);
  const reasons = ['审批', '提问', '等你输入', '出错'];
  const t0 = performance.now();
  let buf = '<div class="convo-list-sec">';
  for (let i = 0; i < 200; i++) {
    const wait = i < 40;
    buf += '<div class="convo-list-item"><button type="button" class="convo-list-row ' + (wait ? 'is-blocked' : 'is-idle') + '">' +
      '<span class="convo-list-text">' +
        '<span class="convo-list-line">' +
          '<span class="convo-list-title mux-name">session-' + i + '-service-worker</span>' +
          '<span class="convo-list-when">' +
            (wait ? '<span class="convo-list-sdot is-blocked"></span><span class="convo-list-reason is-blocked">' + reasons[i % reasons.length] + '</span>' : (i < 65 ? '<span class="convo-list-sdot is-done"></span>' : '') + '<span class="convo-list-when-t">2m</span>') +
          '</span>' +
        '</span>' +
        '<span class="convo-list-sub"><span class="convo-list-now">Running build step ' + i + '</span></span>' +
      '</span></button></div>';
  }
  buf += '</div>';
  host.innerHTML = buf;
  void host.offsetHeight;
  const elapsedMs = performance.now() - t0;
  return { count: host.querySelectorAll('.convo-list-row').length, elapsedMs: Number(elapsedMs.toFixed(2)) };
};
</script>
</head>
<body></body>
</html>`

  const server = http.createServer((_req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(html)
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port

  const cacheBase = join(webDir, 'node_modules', '.cache', 'alma1-layout')
  mkdirSync(cacheBase, { recursive: true })
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const proc = spawn(
    bin,
    [
      '--headless',
      '--disable-gpu',
      '--no-sandbox',
      `--user-data-dir=${chromeUserDataDir}`,
      '--remote-debugging-port=0',
      'about:blank',
    ],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )

  let chromeStderr = ''
  const wsUrl = await new Promise((resolveWs, rejectWs) => {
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

  let ws = null
  try {
    const cdpPort = new URL(wsUrl).port
    const targets = await (await fetch(`http://127.0.0.1:${cdpPort}/json/list`)).json()
    const pageTarget = targets.find((t) => t.type === 'page') ?? targets[0]
    ws = new WebSocket(pageTarget.webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', (ev) => rej(new Error(`CDP WS open error: ${ev?.message ?? 'error'}`)), { once: true })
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
    const evalJson = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }

    await cdp('Page.enable')
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await new Promise((r) => setTimeout(r, 250))

    const widths = [
      { w: 390, h: 844, touch: true },
      { w: 820, h: 1180, touch: true },
      { w: 1440, h: 900, touch: false },
    ]
    const themes = ['light', 'dark']
    const langs = ['zh-CN', 'en']

    for (const vp of widths) {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width: vp.w,
        height: vp.h,
        deviceScaleFactor: vp.touch ? 2 : 1,
        mobile: vp.touch,
      })
      for (const theme of themes) {
        for (const lang of langs) {
          const ctx = `${vp.w}px/${theme}/${lang}`
          const m = await evalJson(`window.__renderAlma1(${JSON.stringify(theme)}, ${JSON.stringify(lang)}, ${vp.w})`)
          assert.equal(m.docOverflowX, false, `[${ctx}] document must not overflow horizontally`)
          assert.equal(m.chipCount, 4, `[${ctx}] expected 4 host filter chips`)
          assert.ok(m.chipHeightSpread <= 1, `[${ctx}] host chips must have uniform height (spread=${m.chipHeightSpread})`)
          assert.equal(m.chipMaxLines, 1, `[${ctx}] host chips must not wrap (maxLines=${m.chipMaxLines})`)
          assert.equal(m.chipDots.length, 2, `[${ctx}] expected 2 pending host dots`)
          for (const d of m.chipDots) {
            assert.ok(d.w >= 5 && d.h >= 5 && d.inside, `[${ctx}] host pending dot invalid: ${JSON.stringify(d)}`)
          }

          assert.equal(m.reasonMetrics.length, 4, `[${ctx}] expected 4 reason tags`)
          for (const r of m.reasonMetrics) {
            assert.equal(r.lines, 1, `[${ctx}] reason tag "${r.text}" must not wrap (lines=${r.lines})`)
            assert.equal(r.insideRow, true, `[${ctx}] reason tag "${r.text}" overflowed row`)
            assert.equal(r.overlapTitle, false, `[${ctx}] reason tag "${r.text}" overlapped row title`)
            assert.ok(r.contrast >= 3.0, `[${ctx}] reason tag "${r.text}" low contrast: ${r.contrast}`)
          }

          assert.ok(m.unreadDotSize && m.unreadDotSize.w >= 6 && m.unreadDotSize.h >= 6, `[${ctx}] unread dot size invalid`)
          assert.equal(m.bannerInsideMain, true, `[${ctx}] waiting banner overflowed container`)
          assert.ok(m.bannerContrast >= 3.5, `[${ctx}] waiting banner low contrast: ${m.bannerContrast}`)

          assert.equal(m.cardOverflowX, false, `[${ctx}] approval card overflowed horizontally`)
          assert.equal(m.sendingTagLines, 1, `[${ctx}] sending tag must not wrap`)
          assert.equal(m.sendingTagInsideOpt, true, `[${ctx}] sending tag overflowed option button`)
          assert.equal(m.sendingTagOverlapLabel, false, `[${ctx}] sending tag overlapped option label`)
          assert.ok(m.sendingTagContrast >= 3.0, `[${ctx}] sending tag low contrast: ${m.sendingTagContrast}`)
          assert.equal(m.foldBtnInsideCard, true, `[${ctx}] fold button overflowed card`)
          assert.ok(m.foldBtnContrast >= 3.5, `[${ctx}] fold button low contrast: ${m.foldBtnContrast}`)
          assert.ok(m.timeoutErrContrast >= 3.5, `[${ctx}] timeout error low contrast: ${m.timeoutErrContrast}`)
          assert.equal(m.openTermInsideMain, true, `[${ctx}] open terminal button overflowed`)
          assert.equal(m.receiptInsideMain, true, `[${ctx}] receipt row overflowed`)
          assert.ok(m.receiptContrast >= 3.5, `[${ctx}] receipt row low contrast: ${m.receiptContrast}`)
        }
      }
    }

    const domBench = await evalJson(`window.__bench200RowsDom()`)
    assert.equal(domBench.count, 200)
    console.log(
      `alma1-layout: passed all 12 matrices (390/820/1440 x light/dark x zh-CN/en); 200-row DOM layout: ${domBench.elapsedMs} ms`,
    )
  } finally {
    if (ws && ws.readyState === WebSocket.OPEN) {
      try {
        ws.close()
      } catch {
        // ignore
      }
    }
    const exitDone = new Promise((resolveExit) => {
      if (proc.exitCode !== null || proc.killed) return resolveExit()
      proc.once('exit', resolveExit)
      setTimeout(resolveExit, 2000)
    })
    try {
      proc.kill('SIGKILL')
    } catch {
      // ignore
    }
    await exitDone
    await new Promise((r) => server.close(() => r()))
    try {
      rmSync(chromeUserDataDir, { recursive: true, force: true })
    } catch {
      // ignore race with Chromium helper processes
    }
  }
}

const bin = findChromium()
if (bin && typeof WebSocket === 'function') {
  await runBrowserChecks(bin)
} else {
  console.log('alma1-layout: browser geometry checks skipped (requires headless Chromium via CHROME_BIN + Node 22 WebSocket)')
}
