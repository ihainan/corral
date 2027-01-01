import assert from 'node:assert/strict'
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const transpile = (code) =>
  ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
const toDataUrl = (code) => `data:text/javascript;base64,${Buffer.from(code).toString('base64')}`

const ansiMod = await import(toDataUrl(transpile(readSrc('../src/terminal/ansi.ts'))))
const fitMod = await import(toDataUrl(transpile(readSrc('../src/terminal/fit.ts'))))
const termKeepMod = await import(toDataUrl(transpile(readSrc('../src/terminal/termViewKeep.ts'))))

const { ansiLines, isBlankAnsiLine, trimAnsiLines, trimPlainLines, uniformAnsiBg } = ansiMod
const { fitToEdge } = fitMod
const { measurePtyBlankTrim } = termKeepMod

// ============================================================================
// 1. Unit tests: fitToEdge. The main terminal reclaims the 14px FitAddon
//    scrollbar gutter only on touch screens (the hover scrollbar would cover
//    the last column with a mouse); the inline fallback panel passes
//    anyPointer and reclaims it on every device. overviewRuler.width always
//    keeps the gutter.
// ============================================================================
{
  const origGetComputedStyle = globalThis.getComputedStyle
  const origMatchMedia = globalThis.matchMedia
  try {
    globalThis.getComputedStyle = (el) => el._style
    const setCoarse = (coarse) => {
      globalThis.matchMedia = (q) => ({ matches: q === '(pointer: coarse)' ? coarse : false })
    }
    const makeEnv = (containerWidth, cellWidth, overviewWidth = 0) => {
      const parent = { _style: { width: `${containerWidth}px` } }
      const termEl = { parentElement: parent, _style: { paddingLeft: '0px', paddingRight: '0px' } }
      const term = {
        element: termEl,
        options: overviewWidth ? { overviewRuler: { width: overviewWidth } } : {},
        _core: { _renderService: { dimensions: { css: { cell: { width: cellWidth, height: 18 } } } } },
      }
      const fit = {
        proposeDimensions() {
          // Simulate @xterm/addon-fit subtracting 14px (or overviewWidth) from container width.
          const sub = overviewWidth || 14
          return { cols: Math.max(2, Math.floor((containerWidth - sub) / cellWidth)), rows: 17 }
        },
      }
      return { term, fit }
    }
    const expectReclaimed = (label, width, cellW, coarse, opts) => {
      setCoarse(coarse)
      const { term, fit } = makeEnv(width, cellW)
      const before = fit.proposeDimensions()
      fitToEdge(fit, term, opts)
      const after = fit.proposeDimensions()
      assert.equal(after.cols, Math.floor(width / cellW), `${label}: fitToEdge cols mismatch`)
      assert.ok(after.cols > before.cols, `${label}: fitToEdge must reclaim the 14px FitAddon gutter (${after.cols} <= ${before.cols})`)
      assert.ok(width - after.cols * cellW < cellW, `${label}: right gap must be < 1 cell`)
      assert.equal(after.rows, before.rows, `${label}: rows must stay unchanged`)
    }

    // Fallback panel (anyPointer): desktop, tablet, phone all fill to < 1 cell on the right.
    for (const [label, width, cellW, coarse] of [
      ['panel desktop', 574, 7.0, false],
      ['panel tablet', 540, 7.0, true],
      ['panel mobile', 335, 7.0, true],
    ]) expectReclaimed(label, width, cellW, coarse, { anyPointer: true })

    // Main terminal (default): touch reclaims, mouse keeps the gutter for the hover scrollbar.
    expectReclaimed('main touch', 335, 7.0, true, undefined)
    setCoarse(false)
    const { term: tDesk, fit: fDesk } = makeEnv(574, 7.0)
    const beforeDesk = fDesk.proposeDimensions()
    fitToEdge(fDesk, tDesk)
    assert.deepEqual(fDesk.proposeDimensions(), beforeDesk, 'main terminal with a mouse must keep the scrollbar gutter')

    // Explicit overviewRuler.width is respected even with anyPointer.
    const { term: tRuler, fit: fRuler } = makeEnv(574, 7.0, 14)
    const beforeRuler = fRuler.proposeDimensions()
    fitToEdge(fRuler, tRuler, { anyPointer: true })
    assert.deepEqual(fRuler.proposeDimensions(), beforeRuler, 'overviewRuler.width must keep gutter')
  } finally {
    globalThis.getComputedStyle = origGetComputedStyle
    globalThis.matchMedia = origMatchMedia
  }
}

// ============================================================================
// 2. Unit tests: trimAnsiLines, trimPlainLines, uniformAnsiBg, measurePtyBlankTrim
// ============================================================================
{
  const bg = '\x1b[48;2;48;52;70m'
  const fg = '\x1b[38;2;198;208;245m'
  const raw = [
    `${bg}                                                                                `,
    `${bg}                                                                                `,
    `${bg}${fg}────────────────────────────────────────────────────────────────────────────────`,
    `${bg}${fg}←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →                                          `,
    `${bg}                                                                                `,
    `${bg}${fg}Review your answers                                                             `,
    `${bg}                                                                                `,
    `${bg}${fg}❯ 1. Submit answers                                                             `,
    `${bg}${fg}  2. Cancel                                                                     `,
    `${bg}                                                                                `,
  ].join('\n')

  const parsed = ansiLines(raw)
  assert.equal(isBlankAnsiLine(parsed[0]), true, 'space-only line with ANSI bg must be treated as blank')
  const trimmed = trimAnsiLines(parsed)
  assert.equal(trimmed.length, 7, 'only leading (2) and trailing (1) blank lines should be trimmed; internal blanks kept')
  assert.match(trimmed[0].map((r) => r.text).join(''), /^─+/, 'first visible line must not be blank')
  assert.equal(isBlankAnsiLine(trimmed[2]), true, 'internal blank line must be preserved')
  assert.match(trimmed[6].map((r) => r.text).join('').trim(), /^2\. Cancel$/, 'last visible line must be 2. Cancel')
  assert.equal(uniformAnsiBg(trimmed), 'rgb(48,52,70)', 'uniform ANSI bg must be detected')

  // Inverse cursor cell on an otherwise blank leading line must NOT be trimmed.
  const cursorTop = ansiLines('\x1b[7m \x1b[0m\nhello\n')
  const cursorTrimmed = trimAnsiLines(cursorTop)
  assert.equal(cursorTrimmed.length, 2, 'leading blank line with inverse cursor must be preserved')

  // Plain line trimming preserves internal blank lines.
  assert.deepEqual(trimPlainLines(['', '   ', 'first', '', 'second', '   ', '']), ['first', '', 'second'])

  // measurePtyBlankTrim: trims leading & trailing blank rows while preserving cursor row & scrollback.
  const makeBuf = (lines, { baseY = 0, viewportY = 0, cursorY = 0 } = {}) => ({
    baseY,
    viewportY,
    cursorY,
    getLine: (y) => (y >= 0 && y < lines.length ? { translateToString: () => lines[y] } : undefined),
  })
  const rows17 = [
    '',
    '   ',
    '────────────────────────',
    '←  ☒ 讨论功能  ✔ Submit  →',
    '',
    'Review your answers',
    '',
    '❯ 1. Submit answers',
    '  2. Cancel',
    '──── Acme 团队内部博客系统 ─',
    '',
    '',
    '',
    '',
    '',
    '',
    '',
  ]
  assert.deepEqual(
    measurePtyBlankTrim(makeBuf(rows17, { cursorY: 7 }), 17),
    { topRows: 2, bottomRows: 7 },
    'should trim 2 leading and 7 trailing blank rows when cursor is inside content',
  )
  // Cursor on row 0: never hide cursor's row.
  assert.deepEqual(
    measurePtyBlankTrim(makeBuf(rows17, { cursorY: 0 }), 17),
    { topRows: 0, bottomRows: 7 },
    'must not hide leading blank rows at or below cursorY',
  )
  // Cursor on row 12 (below content): keep down to cursor row.
  assert.deepEqual(
    measurePtyBlankTrim(makeBuf(rows17, { cursorY: 12 }), 17),
    { topRows: 2, bottomRows: 4 },
    'must keep trailing blank rows up to cursorY',
  )
  // Scrolled up into scrollback: trim nothing.
  assert.deepEqual(
    measurePtyBlankTrim(makeBuf(rows17, { baseY: 10, viewportY: 4, cursorY: 7 }), 17),
    { topRows: 0, bottomRows: 0 },
    'must not trim while scrolled into scrollback',
  )
  // All-blank buffer: trim nothing.
  assert.deepEqual(
    measurePtyBlankTrim(makeBuf(Array(17).fill(''), { cursorY: 0 }), 17),
    { topRows: 0, bottomRows: 0 },
    'all-blank viewport must not collapse',
  )
}

// ============================================================================
// 3. CSS & wiring checks in terminal.css / PaneTerminal / PanelWindow
// ============================================================================
{
  const css = readSrc('../src/styles/terminal.css')
  assert.match(css, /\.convo-panelwin-screen\s*\{[^}]*width:\s*100%;/, '.convo-panelwin-screen must span 100% width')
  assert.match(css, /\.convo-panelwin-lines\s*\{[^}]*min-width:\s*100%;[^}]*width:\s*max-content;/, '.convo-panelwin-lines must expand to at least 100%')
  assert.match(css, /\.convo-pty-term\s*\{[^}]*width:\s*100%;/, '.convo-pty-term must span 100% width')
  assert.match(css, /\.convo-pty-term\s+\.xterm\s*\{[^}]*width:\s*100%;/, '.convo-pty-term .xterm must span 100% width')
  assert.match(css, /\.convo-pty-term\s+\.xterm\s+\.xterm-viewport\s*\{[^}]*background-color:\s*transparent;/, '.convo-pty-term .xterm-viewport must be transparent')
  const paneSrc = readSrc('../src/terminal/PaneTerminal.tsx')
  assert.match(paneSrc, /fitToEdge\(fit,\s*term,\s*\{\s*anyPointer:\s*!main\s*\}\)/, 'PaneTerminal must call fitToEdge(fit, term, { anyPointer: !main })')
  assert.match(paneSrc, /measurePtyBlankTrim\(/, 'PaneTerminal must measure leading/trailing blank rows')
}

// ============================================================================
// 4. Real headless Chromium layout verification across mobile (375), tablet (768),
//    and desktop (1280) in both zh and en (review card + fallback snapshot + xterm PTY).
// ============================================================================
const chromiumCandidates = [
  process.env.CHROME_BIN,
  '/home/alice/.cache/ms-playwright/chromium_headless_shell-1234/chrome-headless-shell-linux64/chrome-headless-shell',
  '/home/alice/.cache/ms-playwright/chromium-1234/chrome-linux64/chrome',
].filter(Boolean)

const chromeBin = chromiumCandidates.find((p) => existsSync(p))

async function runBrowserLayoutChecks(bin) {
  const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
  const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
  const xtermCss = readFileSync(join(webDir, 'node_modules/@xterm/xterm/css/xterm.css'), 'utf8')
  const xtermJs = readFileSync(join(webDir, 'node_modules/@xterm/xterm/lib/xterm.js'), 'utf8')
  const fitJs = readFileSync(join(webDir, 'node_modules/@xterm/addon-fit/lib/addon-fit.js'), 'utf8')
  const fitToEdgeSrc = transpile(readSrc('../src/terminal/fit.ts'))
    .replace(/^import\s+.*$/gm, '')
    .replace(/\bexport\s+/g, '')
  const measureTrimSrc = transpile(readSrc('../src/terminal/termViewKeep.ts'))
    .replace(/^import\s+.*$/gm, '')
    .replace(/\bexport\s+/g, '')
  const ansiHelperSrc = transpile(readSrc('../src/terminal/ansi.ts'))
    .replace(/^import\s+.*$/gm, '')
    .replace(/\bexport\s+/g, '')

  const copy = {
    en: {
      liveHint: 'Click the screen to send keys',
      full: 'Open the whole terminal',
      waiting: 'It is waiting for you in its terminal; this is what the terminal shows.',
      taking: 'Keys now go straight to the terminal: one at a time, no text or paste. Press F6 to leave the screen.',
      review: 'Review your answers',
      submit: 'Submit answers',
      cancel: 'Cancel',
    },
    zh: {
      liveHint: '点击画面即可发送按键',
      full: '打开完整终端',
      waiting: '它在终端里等你操作，这里和终端看到的一样。',
      taking: '现在按键会直接发给终端：只能一个一个按，不能输入文字或粘贴；按 F6 离开画面。',
      review: '确认你的回答',
      submit: '提交回答',
      cancel: '取消',
    },
  }

  const html = `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}\n${xtermCss}</style>
<style>
  body { margin: 0; padding: 12px; background: var(--term-bg, #fff); }
  .shell { max-width: 720px; margin: 0 auto; display: flex; flex-direction: column; gap: 16px; }
</style>
<script>${xtermJs}</script>
<script>${fitJs}</script>
<script>
${fitToEdgeSrc}
${measureTrimSrc}
${ansiHelperSrc}
window.__COPY = ${JSON.stringify(copy)};
window.__renderHarness = function(lang) {
  const c = window.__COPY[lang];
  const root = document.getElementById('root');
  root.innerHTML = '';
  const shell = document.createElement('div');
  shell.className = 'term-root shell';
  root.appendChild(shell);

  // 1) Review confirmation card
  const revCard = document.createElement('div');
  revCard.id = 'review-card';
  revCard.className = 'convo-ask';
  revCard.innerHTML = \`
    <div class="convo-ask-structured">
      <div class="convo-ask-q">\${c.review}</div>
      <dl class="convo-ask-answers">
        <div>
          <dt>讨论的「类型标签」（疑问、纠错、复现结果、合作意向）和作者的「标记已处理并写处理说明」，要不要删？</dt>
          <dd>标记已处理并写处理说明的作用是什么，为什么我们要给作者开放这种功能，有需要吗。</dd>
        </div>
        <div>
          <dt>段落讨论（选中正文某一段后在侧边讨论）要不要保留？</dt>
          <dd>保留 (Recommended)</dd>
        </div>
      </dl>
      <div class="convo-ask-opts">
        <button type="button" class="convo-ask-opt" id="btn-submit"><span class="convo-ask-key is-num">1</span><span class="convo-ask-what"><span class="convo-ask-label">\${c.submit}</span></span></button>
        <button type="button" class="convo-ask-opt" id="btn-cancel"><span class="convo-ask-key is-num">2</span><span class="convo-ask-what"><span class="convo-ask-label">\${c.cancel}</span></span></button>
      </div>
    </div>
  \`;
  window.__submitted = false;
  revCard.querySelector('#btn-submit').addEventListener('click', () => { window.__submitted = true; });
  shell.appendChild(revCard);

  // 2) Fallback snapshot view (<pre class="convo-panelwin-screen">) with leading blank lines + #303446 bg
  const bg = '\\x1b[48;2;48;52;70m';
  const fg = '\\x1b[38;2;198;208;245m';
  const rawSnap = [
    bg + '                                                                                ',
    bg + '                                                                                ',
    bg + fg + '────────────────────────────────────────────────────────────────────────────────',
    bg + fg + '←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →                                          ',
    bg + '                                                                                ',
    bg + fg + 'Review your answers                                                             ',
    bg + fg + '❯ 1. Submit answers                                                             ',
    bg + fg + '  2. Cancel                                                                     ',
    bg + fg + '──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─',
    bg + '                                                                                ',
  ].join('\\n');
  const displayLines = trimAnsiLines(ansiLines(rawSnap));
  const screenBg = uniformAnsiBg(displayLines);
  const snapCard = document.createElement('div');
  snapCard.id = 'snap-card';
  snapCard.className = 'convo-panelwin';
  snapCard.innerHTML = \`
    <div class="convo-panelwin-head is-live">
      <span class="convo-panelwin-hint">\${c.liveHint}</span>
      <div class="convo-panelwin-head-acts"><button type="button" class="link-btn convo-panelwin-close">\${c.full}</button></div>
    </div>
    <p class="convo-panelwin-note">\${c.waiting}</p>
    <div class="convo-panelwin-taking"><span>\${c.taking}</span></div>
    <div class="convo-panelwin-view">
      <pre class="convo-panelwin-screen" id="snap-pre"><div class="convo-panelwin-lines" id="snap-lines"></div></pre>
    </div>
  \`;
  const preEl = snapCard.querySelector('#snap-pre');
  if (screenBg) preEl.style.background = screenBg;
  const linesWrap = snapCard.querySelector('#snap-lines');
  for (const runs of displayLines) {
    const div = document.createElement('div');
    div.className = 'convo-panelwin-line';
    if (!runs.length) {
      div.textContent = ' ';
    } else {
      for (const r of runs) {
        const sp = document.createElement('span');
        if (r.color) sp.style.color = r.color;
        if (r.background) sp.style.background = r.background;
        sp.textContent = r.text;
        div.appendChild(sp);
      }
    }
    linesWrap.appendChild(div);
  }
  shell.appendChild(snapCard);

  // 3) Fallback live PTY view (PaneTerminal xterm.js + fitToEdge + blank-row visual trim)
  const ptyCard = document.createElement('div');
  ptyCard.id = 'pty-card';
  ptyCard.className = 'convo-panelwin';
  ptyCard.innerHTML = \`
    <div class="convo-panelwin-head is-live">
      <span class="convo-panelwin-hint">\${c.liveHint}</span>
      <div class="convo-panelwin-head-acts"><button type="button" class="link-btn convo-panelwin-close">\${c.full}</button></div>
    </div>
    <p class="convo-panelwin-note">\${c.waiting}</p>
    <div class="convo-panelwin-taking"><span>\${c.taking}</span></div>
    <div class="convo-pty-wrap" id="pty-wrap" style="background: #303446">
      <div class="convo-pty-clip" id="pty-clip">
        <div class="convo-pty-term" id="pty-term"></div>
      </div>
    </div>
  \`;
  shell.appendChild(ptyCard);

  const host = ptyCard.querySelector('#pty-term');
  const clip = ptyCard.querySelector('#pty-clip');
  const term = new window.Terminal({
    fontFamily: "Menlo, Consolas, monospace",
    fontSize: 13,
    lineHeight: 1.25,
    scrollback: 3000,
    allowProposedApi: true,
    theme: { background: '#303446', foreground: '#c6d0f5' },
  });
  const fit = new window.FitAddon.FitAddon();
  term.loadAddon(fit);
  fitToEdge(fit, term, { anyPointer: true });
  term.open(host);
  const dims = fit.proposeDimensions();
  if (dims && dims.cols > 0 && dims.rows > 0) term.resize(dims.cols, dims.rows);
  const rowsBefore = term.rows;

  return new Promise((resolveDone) => {
    const ptyLines = [
      '',
      '',
      '',
      '────────────────────────────────────────────────────────────────────────────────',
      '←  ☒ 讨论功能  ☒ 段落讨论  ✔ Submit  →',
      '',
      'Review your answers',
      '',
      '❯ 1. Submit answers',
      '  2. Cancel',
      '──────────────────────────────────────────────────────── Acme 团队内部博客系统 ─',
    ];
    // Position cursor at row 8 (❯ 1. Submit answers) using CSI H (1-based row 9, col 1).
    term.write(ptyLines.join('\\r\\n') + '\\x1b[9;1H', () => {
      const cell = term._core._renderService.dimensions.css.cell;
      const trim = measurePtyBlankTrim(term.buffer.active, term.rows);
      const topPx = Math.floor(trim.topRows * cell.height);
      const botPx = Math.floor(trim.bottomRows * cell.height);
      const minH = Math.min(host.clientHeight, Math.ceil(cell.height * 4));
      const clipH = topPx > 0 || botPx > 0 ? Math.max(minH, Math.round(host.clientHeight - topPx - botPx)) : undefined;
      if (clipH) clip.style.height = clipH + 'px';
      if (topPx) host.style.marginTop = '-' + topPx + 'px';

      requestAnimationFrame(() => {
        const revRect = revCard.getBoundingClientRect();
        const btnSubmit = revCard.querySelector('#btn-submit');
        btnSubmit.click();
        const submitRect = btnSubmit.getBoundingClientRect();

        const snapCardRect = snapCard.getBoundingClientRect();
        const snapPreRect = preEl.getBoundingClientRect();
        const snapLinesRect = linesWrap.getBoundingClientRect();
        const firstSnapLineText = linesWrap.firstElementChild?.textContent ?? '';

        const ptyCardRect = ptyCard.getBoundingClientRect();
        const ptyWrapRect = ptyCard.querySelector('#pty-wrap').getBoundingClientRect();
        const ptyClipRect = clip.getBoundingClientRect();
        const ptyTermRect = host.getBoundingClientRect();
        const xtermScreenRect = host.querySelector('.xterm-screen').getBoundingClientRect();
        const firstContentRowTop = xtermScreenRect.top + trim.topRows * cell.height;

        const preCs = getComputedStyle(preEl);
        const preContentWidth = preEl.clientWidth - parseFloat(preCs.paddingLeft) - parseFloat(preCs.paddingRight);
        resolveDone({
          review: {
            cardWidth: revRect.width,
            overflowX: revCard.scrollWidth - revCard.clientWidth,
            submitVisible: submitRect.width > 0 && submitRect.height > 0,
            submitted: window.__submitted,
          },
          snapshot: {
            cardInnerWidth: snapCard.clientWidth,
            preWidth: snapPreRect.width,
            linesWidth: snapLinesRect.width,
            preContentWidth,
            firstLineTrimmed: firstSnapLineText.trim(),
            lineCount: linesWrap.children.length,
            bg: preCs.backgroundColor,
          },
          pty: {
            cardInnerWidth: ptyCard.clientWidth,
            wrapWidth: ptyWrapRect.width,
            termWidth: ptyTermRect.width,
            screenWidth: xtermScreenRect.width,
            rightGap: ptyTermRect.width - xtermScreenRect.width,
            cellWidth: cell.width,
            cellHeight: cell.height,
            cols: term.cols,
            rowsBefore,
            rowsAfter: term.rows,
            cursorY: term.buffer.active.cursorY,
            topRows: trim.topRows,
            firstContentOffsetFromClipTop: firstContentRowTop - ptyClipRect.top,
          },
        });
      });
    });
  });
};
</script>
</head>
<body><div id="root"></div></body>
</html>`

  const server = http.createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(html)
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port

  const profileDir = mkdtempSync(join(tmpdir(), 'corral-fallback-layout-'))
  const proc = spawn(
    bin,
    [
      '--headless',
      '--disable-gpu',
      '--no-sandbox',
      ...testBrowserFlags,
      `--user-data-dir=${profileDir}`,
      '--remote-debugging-port=0',
      'about:blank',
    ],
    { stdio: ['ignore', 'pipe', 'pipe'] },
  )

  try {
    const wsUrl = await new Promise((resolveWs, rejectWs) => {
      let stderr = ''
      const timer = setTimeout(() => rejectWs(new Error(`Chromium CDP timed out: ${stderr}`)), 60000) // cold start on a loaded CI runner can take well over 15 s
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
    const cdpPort = new URL(wsUrl).port
    const pageTarget = await waitPageTarget(cdpPort)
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
    const send = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = nextId++
        pending.set(id, { res, rej })
        ws.send(JSON.stringify({ id, method, params }))
      })

    await send('Page.enable')
    await send('Runtime.enable')
    const loaded = new Promise((res) => {
      const onMsg = (ev) => {
        const m = JSON.parse(ev.data)
        if (m.method === 'Page.loadEventFired') {
          ws.removeEventListener('message', onMsg)
          res()
        }
      }
      ws.addEventListener('message', onMsg)
    })
    await send('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await loaded

    const evalJson = async (expression) => {
      const r = await send('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) throw new Error(JSON.stringify(r.exceptionDetails))
      return r.result.value
    }
    const setViewport = async (width, height, mobile) => {
      await send('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: 2,
        mobile,
      })
      await waitViewportReady(evalJson, width, height, { mobile })
    }

    const viewports = [
      { name: 'mobile', width: 375, height: 812 },
      { name: 'tablet', width: 768, height: 1024 },
      { name: 'desktop', width: 1280, height: 800 },
    ]
    const summary = []
    for (const vp of viewports) {
      await setViewport(vp.width, vp.height, vp.name === 'mobile')
      for (const lang of ['zh', 'en']) {
        const evalRes = await send('Runtime.evaluate', {
          expression: `window.__renderHarness(${JSON.stringify(lang)})`,
          awaitPromise: true,
          returnByValue: true,
        })
        if (evalRes.exceptionDetails) {
          throw new Error(`Harness error (${vp.name}/${lang}): ${JSON.stringify(evalRes.exceptionDetails)}`)
        }
        const m = evalRes.result.value
        const tag = `${vp.name}/${lang}`

        // Review confirmation card assertions
        assert.equal(m.review.submitVisible, true, `${tag}: review submit button must be visible`)
        assert.equal(m.review.submitted, true, `${tag}: review submit click must work`)
        assert.ok(m.review.overflowX <= 1, `${tag}: review card horizontal overflow ${m.review.overflowX}px`)

        // Fallback snapshot (<pre>) assertions
        assert.ok(
          Math.abs(m.snapshot.preWidth - m.snapshot.cardInnerWidth) <= 1.5,
          `${tag}: snapshot <pre> width ${m.snapshot.preWidth} != card inner width ${m.snapshot.cardInnerWidth}`,
        )
        assert.ok(
          m.snapshot.linesWidth >= m.snapshot.preContentWidth - 1,
          `${tag}: snapshot lines wrapper width ${m.snapshot.linesWidth} < pre content width ${m.snapshot.preContentWidth}`,
        )
        assert.ok(m.snapshot.firstLineTrimmed.length > 0, `${tag}: snapshot first rendered line must not be blank`)
        assert.equal(m.snapshot.lineCount, 7, `${tag}: snapshot must preserve internal blank lines (7 lines)`)
        assert.equal(m.snapshot.bg, 'rgb(48, 52, 70)', `${tag}: snapshot bg must match uniform ANSI pane bg`)

        // Fallback live PTY (xterm.js) assertions
        assert.ok(
          Math.abs(m.pty.wrapWidth - m.pty.cardInnerWidth) <= 1.5,
          `${tag}: PTY wrap width ${m.pty.wrapWidth} != card inner width ${m.pty.cardInnerWidth}`,
        )
        assert.ok(
          m.pty.rightGap >= -0.5 && m.pty.rightGap < m.pty.cellWidth + 0.5,
          `${tag}: PTY right gap ${m.pty.rightGap.toFixed(2)}px must be < 1 cell (${m.pty.cellWidth.toFixed(2)}px)`,
        )
        assert.equal(m.pty.topRows, 3, `${tag}: PTY must detect 3 leading blank rows`)
        assert.ok(
          Math.abs(m.pty.firstContentOffsetFromClipTop) <= 1.5,
          `${tag}: PTY first content row offset from clip top = ${m.pty.firstContentOffsetFromClipTop}px (want ~0px)`,
        )
        assert.equal(m.pty.rowsAfter, m.pty.rowsBefore, `${tag}: PTY rows must not change when trimming blank rows`)
        assert.equal(m.pty.cursorY, 8, `${tag}: PTY cursorY must stay on exact row 8 (not shifted)`)

        summary.push(
          `${tag}: ptyGap=${m.pty.rightGap.toFixed(1)}px/${m.pty.cellWidth.toFixed(1)}px(cols=${m.pty.cols}), snap=${Math.round(m.snapshot.preWidth)}/${Math.round(m.snapshot.cardInnerWidth)}px, topTrim=${m.pty.topRows}rows(cursorY=${m.pty.cursorY})`,
        )
      }
    }
    ws.close()
    console.log('browser layout checks (3 viewports x 2 languages):')
    for (const line of summary) console.log('  ' + line)
  } finally {
    try { proc.kill('SIGKILL') } catch {}
    server.close()
    try { rmSync(profileDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }) } catch {}
  }
}

if (chromeBin && typeof WebSocket === 'function') {
  await runBrowserLayoutChecks(chromeBin)
} else {
  console.log('browser layout checks: skipped (requires headless Chromium + Node 22 WebSocket)')
}

console.log('fallbackTerminalLayout: all tests passed')
