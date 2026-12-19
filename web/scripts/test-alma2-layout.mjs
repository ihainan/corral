import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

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
  .alma2-stage { width: 100%; min-height: 100vh; display: flex; flex-direction: column; background: var(--term-bg); color: var(--term-fg); }
  .alma2-split { display: flex; width: 100%; min-height: 100vh; }
  .alma2-split.is-narrow { flex-direction: column; }
  .alma2-sidebar { width: 100%; max-width: 320px; border-right: 1px solid var(--term-line); background: var(--term-chrome); padding: 8px; box-sizing: border-box; }
  .alma2-split.is-narrow .alma2-sidebar { max-width: 100%; border-right: 0; border-bottom: 1px solid var(--term-line); }
  .alma2-main { flex: 1; min-width: 0; display: flex; flex-direction: column; justify-content: space-between; padding: 12px; gap: 12px; box-sizing: border-box; }
  .alma2-thread { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
  .alma2-composer { display: flex; align-items: center; gap: 8px; padding: 8px 10px; border: 1px solid var(--term-line); border-radius: var(--r); background: var(--term-chrome); min-height: 44px; box-sizing: border-box; }
  .alma2-composer textarea { flex: 1; min-width: 0; height: 26px; border: 0; background: transparent; color: var(--term-fg); font: inherit; resize: none; }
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
  const w = r.width - left - right;
  const h = r.height - top - bottom;
  return {
    left: r.left + left,
    right: r.right - right,
    top: r.top + top,
    bottom: r.bottom - bottom,
    width: Math.max(r.width, w),
    height: Math.max(r.height, h),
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
  return { r: fg.r * a + bg.r * (1 - a), g: fg.g * a + bg.g * (1 - a), b: fg.b * a + bg.b * (1 - a), a: 1 };
}
function relLum(c) {
  const f = (v) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
  };
  return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.7152 * 0 + 0.0722 * f(c.b);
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

window.__renderAlma2 = function(theme, lang, width) {
  document.documentElement.setAttribute('data-theme', theme);
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  const isZh = lang === 'zh-CN';
  const narrow = width < 820;
  const rootCls = theme === 'dark' ? 'term-root dark' : 'term-root light';

  const foldText = isZh
    ? '运行 3 条命令，编辑 2 个文件，读取 4 个文件'
    : 'Ran 3 commands, edited 2 files, read 4 files';
  const rejectedTag = isZh ? '1 项被拒绝' : '1 rejected';
  const editsCount = isZh ? '2 个文件' : '2 files';
  const workedText = isZh ? '工作了 1 分 12 秒' : 'Worked for 1m 12s';
  const runSep = isZh ? '：' : ': ';
  const runTokens = isZh ? '2.8K token' : '2.8K tokens';
  const longCmd = 'go test -v -count=1 ./internal/convo ./internal/web -run "TestTurnSummaryAndRejectedTools|TestExitedAgentsAcrossAllFiveProviders" --extra-flag=very-long-argument-that-must-truncate-cleanly';
  const errTag = isZh ? '出错' : 'Error';
  const exitedTag = isZh ? '已退出' : 'Exited';
  const errSub = isZh ? '进程异常退出（退出码 137）' : 'Exited with code 137';

  document.body.innerHTML =
    '<div class="' + rootCls + ' alma2-stage">' +
      '<div class="alma2-split' + (narrow ? ' is-narrow' : '') + '">' +
        '<aside class="alma2-sidebar">' +
          '<div class="convo-list-row">' +
            '<div class="convo-list-main">' +
              '<div class="convo-list-top">' +
                '<span class="convo-list-title">backend-api-migration-worker-long-session-name</span>' +
                '<span class="convo-list-reason is-failed">' + errTag + '</span>' +
              '</div>' +
              '<div class="convo-list-sub">' + errSub + '</div>' +
            '</div>' +
          '</div>' +
          '<div class="convo-list-row">' +
            '<div class="convo-list-main">' +
              '<div class="convo-list-top">' +
                '<span class="convo-list-title">frontend-build-verification-completed-normally</span>' +
                '<span class="convo-list-exited">' + exitedTag + '</span>' +
              '</div>' +
            '</div>' +
          '</div>' +
        '</aside>' +
        '<main class="alma2-main">' +
          '<div class="alma2-thread">' +
            '<div class="convo-work">' +
              '<button type="button" class="convo-work-head convo-fold is-rejected" aria-expanded="false">' +
                '<span class="convo-work-summary">' + foldText + '</span>' +
                '<span class="convo-rejected">' + rejectedTag + '</span>' +
              '</button>' +
              '<div class="convo-step-row" data-tool-status="rejected">' +
                '<span class="convo-step-verb">Bash</span>' +
                '<span class="convo-step-obj">rm -rf /var/cache/very-long-path-to-production-artifacts</span>' +
                '<span class="convo-rejected">' + (isZh ? '已拒绝' : 'Rejected') + '</span>' +
              '</div>' +
            '</div>' +
            '<div class="convo-turn-edits">' +
              '<button type="button" class="convo-edits-pill" aria-expanded="true">' +
                '<span class="convo-diff-add">+42</span>' +
                '<span class="convo-diff-del">−18</span>' +
                '<span class="convo-edits-dot">·</span>' +
                '<span class="convo-edits-count">' + editsCount + '</span>' +
              '</button>' +
              '<div class="convo-changes convo-edits-drawer">' +
                '<div class="convo-changes-file-wrap is-open">' +
                  '<button type="button" class="convo-changes-file" aria-expanded="true">' +
                    '<span class="convo-changes-path">internal/convo/turn_summary.go</span>' +
                    '<span class="convo-diff-add">+30</span>' +
                    '<span class="convo-diff-del">−10</span>' +
                  '</button>' +
                  '<div class="convo-inline-diff">' +
                    '<pre class="convo-hunks">+ func summarizeTurn(entries []Entry) Summary</pre>' +
                  '</div>' +
                '</div>' +
              '</div>' +
            '</div>' +
            '<div class="convo-worked-divider">' +
              '<span class="convo-worked-line"></span>' +
              '<span class="convo-worked-label">' + workedText + '</span>' +
              '<span class="convo-worked-line"></span>' +
            '</div>' +
          '</div>' +
          '<div class="convo-dock">' +
            '<div class="convo-runbar is-open" role="region">' +
              '<div class="convo-runbar-detail">' +
                '<div class="convo-runbar-detail-head">' +
                  '<span class="convo-runbar-detail-title">Bash</span>' +
                  '<button type="button" class="convo-runbar-detail-close" aria-label="Close">×</button>' +
                '</div>' +
                '<pre class="convo-runbar-detail-body">' + longCmd + '</pre>' +
              '</div>' +
              '<div class="convo-runbar-row">' +
                '<span class="convo-runbar-dot"></span>' +
                '<button type="button" class="convo-runbar-info" aria-expanded="true">' +
                  '<span class="convo-runbar-text">' +
                    '<span class="convo-runbar-tool">Bash</span>' +
                    '<span class="convo-runbar-sep">' + runSep + '</span>' +
                    '<span class="convo-runbar-desc">' + longCmd + '</span>' +
                  '</span>' +
                '</button>' +
                '<span class="convo-runbar-meta">' +
                  '<span class="convo-runbar-tokens">' + runTokens + '</span>' +
                  '<span class="convo-runbar-meta-sep" aria-hidden="true">·</span>' +
                  '<span class="convo-runbar-time">0:42</span>' +
                '</span>' +
              '</div>' +
            '</div>' +
            '<div class="alma2-composer"><textarea placeholder="Message"></textarea></div>' +
          '</div>' +
        '</main>' +
      '</div>' +
    '</div>';

  void document.body.offsetHeight;

  const docOverflowX = document.documentElement.scrollWidth > document.documentElement.clientWidth + 1;
  const runRow = document.querySelector('.convo-runbar-row');
  const runInfo = document.querySelector('.convo-runbar-info');
  const runText = document.querySelector('.convo-runbar-text');
  const runMeta = document.querySelector('.convo-runbar-meta');
  const runTokensEl = document.querySelector('.convo-runbar-tokens');
  const runTime = document.querySelector('.convo-runbar-time');
  const runStop = document.querySelector('.convo-runbar-stop');
  const runDotsep = document.querySelector('.convo-runbar-dotsep');
  const runClose = document.querySelector('.convo-runbar-detail-close');
  const runDetail = document.querySelector('.convo-runbar-detail');
  const composer = document.querySelector('.alma2-composer');
  const editsPill = document.querySelector('.convo-edits-pill');
  const workedLabel = document.querySelector('.convo-worked-label');
  const exitedBadge = document.querySelector('.convo-list-exited');
  const errBadge = document.querySelector('.convo-list-reason.is-failed');
  const rejectedBadge = document.querySelector('.convo-work .convo-rejected');

  const rRow = rect(runRow);
  const rInfo = rect(runInfo);
  const rMeta = rect(runMeta);
  const rComposer = rect(composer);
  const rDetail = rect(runDetail);
  const hInfo = hitBox(runInfo);
  const hClose = hitBox(runClose);
  const hEdits = hitBox(editsPill);

  return {
    docOverflowX,
    runRowHeight: rRow.height,
    runRowOverflowX: runRow.scrollWidth > runRow.clientWidth + 1,
    runTextLines: linesOf(runText),
    runTextTruncated: runText.scrollWidth > runText.clientWidth,
    runHasStop: !!runStop,
    runHasDotsep: !!runDotsep,
    runTokensLines: linesOf(runTokensEl),
    runTimeLines: linesOf(runTime),
    infoMetaOverlap: rInfo.right > rMeta.left - 1,
    runAboveComposer: rRow.bottom <= rComposer.top + 1,
    detailAboveRow: rDetail.bottom <= rRow.top + 1,
    composerHeight: rComposer.height,
    hitHeights: {
      runInfo: hInfo.height,
      runClose: hClose.height,
      editsPill: hEdits.height,
    },
    editsPillLines: linesOf(editsPill),
    workedLabelLines: linesOf(workedLabel),
    exitedLines: linesOf(exitedBadge),
    errLines: linesOf(errBadge),
    contrasts: {
      runTool: Number(elementContrast(document.querySelector('.convo-runbar-tool')).toFixed(2)),
      runTokens: Number(elementContrast(runTokensEl).toFixed(2)),
      runTime: Number(elementContrast(runTime).toFixed(2)),
      exited: Number(elementContrast(exitedBadge).toFixed(2)),
      err: Number(elementContrast(errBadge).toFixed(2)),
      rejected: Number(elementContrast(rejectedBadge).toFixed(2)),
      editsPill: Number(elementContrast(editsPill).toFixed(2)),
    },
  };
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

  const cacheBase = join(webDir, 'node_modules', '.cache', 'alma2-layout')
  mkdirSync(cacheBase, { recursive: true })
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const proc = spawn(
    bin,
    [
      '--headless',
      '--disable-gpu',
      '--no-sandbox',
      `--user-data-dir=${chromeUserDataDir}`,
      ...testBrowserFlags,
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
    const pageTarget = await waitPageTarget(cdpPort)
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
      { w: 375, h: 812, touch: true },
      { w: 390, h: 844, touch: true },
      { w: 768, h: 1024, touch: true },
      { w: 820, h: 1180, touch: true },
      { w: 1280, h: 800, touch: false },
      { w: 1440, h: 900, touch: false },
      { w: 2560, h: 1440, touch: false },
    ]
    const themes = ['light', 'dark']
    const langs = ['zh-CN', 'en']

    const setViewport = async (width, height, touch) => {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: touch ? 2 : 1,
        mobile: touch,
      })
      await waitViewportReady(evalJson, width, height, { mobile: touch })
    }

    for (const vp of widths) {
      await setViewport(vp.w, vp.h, vp.touch)
      for (const theme of themes) {
        for (const lang of langs) {
          const ctx = `${vp.w}px/${theme}/${lang}`
          const m = await evalJson(`window.__renderAlma2(${JSON.stringify(theme)}, ${JSON.stringify(lang)}, ${vp.w})`)
          assert.equal(m.docOverflowX, false, `[${ctx}] document must not overflow horizontally`)
          assert.equal(m.runRowOverflowX, false, `[${ctx}] running status bar row overflowed horizontally`)
          assert.ok(m.runRowHeight <= 44, `[${ctx}] running bar row must stay compact (height=${m.runRowHeight})`)
          assert.equal(m.runTextLines, 1, `[${ctx}] running bar text must stay single-line`)
          assert.equal(m.runHasStop, false, `[${ctx}] running bar must not render a duplicate stop button`)
          assert.equal(m.runHasDotsep, false, `[${ctx}] running bar must not render a stray dot separator`)
          assert.equal(m.runTokensLines, 1, `[${ctx}] token count in running bar must not wrap`)
          assert.equal(m.runTimeLines, 1, `[${ctx}] elapsed timer must not wrap`)
          assert.equal(m.infoMetaOverlap, false, `[${ctx}] running bar info overlapped meta (tokens + elapsed timer)`)
          assert.equal(m.runAboveComposer, true, `[${ctx}] running status bar must sit above composer without occluding it`)
          assert.equal(m.detailAboveRow, true, `[${ctx}] running bar detail panel must sit above the row`)
          assert.ok(m.composerHeight >= 44, `[${ctx}] composer squeezed below 44px (${m.composerHeight})`)
          if (vp.w === 390) {
            assert.equal(m.runTextTruncated, true, `[${ctx}] long command must truncate cleanly on phone`)
          }
          for (const [k, h] of Object.entries(m.hitHeights)) {
            assert.ok(h >= 43.5, `[${ctx}] touch target ${k} height ${h} < 44px`)
          }
          assert.equal(m.editsPillLines, 1, `[${ctx}] edits diff pill must not wrap`)
          assert.equal(m.workedLabelLines, 1, `[${ctx}] worked duration label must not wrap`)
          assert.equal(m.exitedLines, 1, `[${ctx}] exited badge must not wrap`)
          assert.equal(m.errLines, 1, `[${ctx}] error badge must not wrap`)
          for (const [k, c] of Object.entries(m.contrasts)) {
            assert.ok(c >= 3.5, `[${ctx}] low contrast for ${k}: ${c}`)
          }
        }
      }
    }

    console.log('alma2-layout: passed all 28 matrices (375/390/768/820/1280/1440/2560 x light/dark x zh-CN/en)')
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
      rmSync(chromeUserDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
    } catch {
      // ignore
    }
  }
}

const bin = findChromium()
if (bin && typeof WebSocket === 'function') {
  await runBrowserChecks(bin)
} else {
  console.log('alma2-layout: browser geometry checks skipped (requires headless Chromium via CHROME_BIN + Node 24 WebSocket)')
}
