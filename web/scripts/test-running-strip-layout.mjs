import assert from 'node:assert/strict'
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir, tmpdir } from 'node:os'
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

const bgMod = await import(toDataUrl(transpile(readSrc('../src/terminal/bgTaskFormat.ts'))))
const { formatRunningWorkSummary } = bgMod

const enStrings = {
  'convo.bgSubagentCountOne': '1 subagent',
  'convo.bgSubagentCount': '{n} subagents',
  'convo.bgCmdCountOne': '1 background command',
  'convo.bgCmdCount': '{n} background commands',
  'convo.bgRunningMixed': '{agents}, {cmds} running',
  'convo.bgRunningCmds1': '1 background command running',
  'convo.bgNested': ', {n} more sent off by them',
}
const zhStrings = {
  'convo.bgSubagentCountOne': '1 个子智能体',
  'convo.bgSubagentCount': '{n} 个子智能体',
  'convo.bgCmdCountOne': '1 条后台命令',
  'convo.bgCmdCount': '{n} 条后台命令',
  'convo.bgRunningMixed': '{agents}、{cmds}运行中',
  'convo.bgRunningCmds1': '1 条后台命令运行中',
  'convo.bgNested': '，另有 {n} 个由它们派生',
}
const makeTr = (dict) => (key, vars = {}) =>
  (dict[key] ?? key).replace(/\{(\w+)\}/g, (_, k) => String(vars[k] ?? ''))

const sampleItems = [
  { kind: 'agent' },
  { kind: 'agent' },
  { kind: 'agent' },
  { kind: 'cmd' },
  { kind: 'cmd' },
]
const longEnSummary = formatRunningWorkSummary(sampleItems, undefined, 3, makeTr(enStrings))
const longZhSummary = formatRunningWorkSummary(sampleItems, undefined, 3, makeTr(zhStrings))
assert.equal(
  longEnSummary,
  '3 subagents, 2 background commands running, 3 more sent off by them',
  'formatRunningWorkSummary must produce the expected long English summary',
)
assert.equal(
  longZhSummary,
  '3 个子智能体、2 条后台命令运行中，另有 3 个由它们派生',
  'formatRunningWorkSummary must produce the expected Chinese summary',
)

// ============================================================================
// 1. Static CSS contract checks on terminal.css (fail on old CSS, pass on fix)
// ============================================================================
{
  const css = readSrc('../src/styles/terminal.css')

  const runningRule = /\.convo-running\s*\{([^}]*)\}/.exec(css)
  assert.ok(runningRule, '.convo-running rule must exist in terminal.css')
  assert.match(
    runningRule[1],
    /\bcontainer(?:-type)?\s*:[^;]*inline-size/,
    '.convo-running must declare an inline-size container so narrow desktop panes do not depend on viewport @media',
  )

  const firstRule = /\.convo-running-first\s*\{([^}]*)\}/.exec(css)
  assert.ok(firstRule, '.convo-running-first rule must exist in terminal.css')
  assert.match(
    firstRule[1],
    /\boverflow\s*:\s*(?:hidden|clip)\b/,
    '.convo-running-first must clip overflow so its flex:none children cannot paint onto .convo-running-more',
  )
  assert.match(
    firstRule[1],
    /\bcontainer(?:-type)?\s*:[^;]*running-first[^;]*inline-size/,
    '.convo-running-first must declare the running-first inline-size container to hide as a whole when cramped',
  )

  const sinceRule = /\.convo-running-since\s*\{([^}]*)\}/.exec(css)
  assert.ok(sinceRule, '.convo-running-since rule must exist in terminal.css')
  assert.match(
    sinceRule[1],
    /\bwhite-space\s*:\s*nowrap\b/,
    '.convo-running-since must stay on one line (white-space: nowrap)',
  )

  const firstContainerBodies = [...css.matchAll(/@container\s+running-first\s*\(max-width:\s*\d+px\)\s*\{([\s\S]*?)\n\}/g)].map((m) => m[1])
  assert.ok(firstContainerBodies.length > 0, 'terminal.css must define @container running-first (max-width: ...) to hide cramped first-item fragments')
  const firstContainerAll = firstContainerBodies.join('\n')
  assert.match(
    firstContainerAll,
    /\.convo-running:has\(\.convo-running-more\)\s+\.convo-running-first::before[\s\S]*display:\s*none/,
    '@container running-first must hide .convo-running-first::before (no stray middot)',
  )
  assert.match(
    firstContainerAll,
    /\.convo-running:has\(\.convo-running-more\)\s+\.convo-running-first\s*>\s*\*[\s\S]*display:\s*none/,
    '@container running-first must hide all .convo-running-first children as a whole (no clipped duration fragment)',
  )

  const gchPathRule = /^\.gch-path\s*\{([^}]*)\}/m.exec(css)
  assert.ok(gchPathRule, '.gch-path rule must exist in terminal.css')
  assert.match(
    gchPathRule[1],
    /\boverflow\s*:\s*(?:hidden|clip)\b/,
    '.gch-path must clip overflow so renamed-file metadata cannot spill into trailing diff counts',
  )
}

// ============================================================================
// 2. Real headless Chromium geometry checks at 320, 390, 680, and 1000px
//    (reuses the CDP harness pattern from test-fallback-terminal-layout.mjs)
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
      // ignore unreadable cache
    }
  }
  return candidates.find((p) => existsSync(p))
}

async function runBrowserChecks(bin) {
  const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
  const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')

  const cases = [
    {
      id: 'en-long-many',
      summary: longEnSummary,
      firstLabel: 'Inspect deployment logs and rollout verification',
      firstSince: '3m 3s',
      toggleLabel: 'Show all 8',
      hasIcon: true,
    },
    {
      id: 'zh-long-many',
      summary: longZhSummary,
      firstLabel: '检查部署日志并确认灰度状态',
      firstSince: '6 分 25 秒',
      toggleLabel: '显示全部 8 项',
      hasIcon: true,
    },
    {
      id: 'en-single',
      summary: '1 background command running',
      firstLabel: 'pnpm test:e2e --project=chromium',
      firstSince: '3m 3s',
      toggleLabel: null,
      hasIcon: false,
    },
  ]

  const html = `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}</style>
<style>
  body { margin: 0; padding: 12px; background: var(--term-bg, #fff); }
  #stage { width: 680px; }
</style>
<script>
const CASES = ${JSON.stringify(cases)};
const ICON_SVG = '<svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true"><circle cx="7" cy="7" r="5" fill="none" stroke="currentColor" stroke-width="1.5"/></svg>';
const CHEV_SVG = '<svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true"><path d="M3 9l4-4 4 4" fill="none" stroke="currentColor" stroke-width="1.5"/></svg>';

function rectObj(r) {
  return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
}

window.__measureAt = function(containerWidth, theme) {
  const stage = document.getElementById('stage');
  stage.style.width = containerWidth + 'px';
  stage.className = 'term-root ' + theme;
  stage.innerHTML = '';

  const results = [];
  for (const c of CASES) {
    const strip = document.createElement('div');
    strip.className = 'convo-running';
    strip.innerHTML =
      '<div class="convo-running-head">' +
        '<span class="convo-running-spin" style="display:inline-flex">' + ICON_SVG + '</span>' +
        '<span class="convo-running-sum" role="status"></span>' +
        '<span class="convo-running-first">' +
          (c.hasIcon ? '<span class="convo-running-first-ic" aria-hidden="true">' + ICON_SVG + '</span>' : '') +
          '<button type="button" class="convo-running-what"></button>' +
          '<span class="convo-running-since"></span>' +
        '</span>' +
        (c.toggleLabel
          ? '<button type="button" class="convo-running-more" aria-expanded="false"><span></span>' + CHEV_SVG + '</button>'
          : '') +
      '</div>';
    strip.querySelector('.convo-running-sum').textContent = c.summary;
    strip.querySelector('.convo-running-what').textContent = c.firstLabel;
    strip.querySelector('.convo-running-since').textContent = c.firstSince;
    if (c.toggleLabel) strip.querySelector('.convo-running-more span').textContent = c.toggleLabel;
    stage.appendChild(strip);

    const head = strip.querySelector('.convo-running-head');
    const sum = strip.querySelector('.convo-running-sum');
    const first = strip.querySelector('.convo-running-first');
    const what = strip.querySelector('.convo-running-what');
    const since = strip.querySelector('.convo-running-since');
    const more = strip.querySelector('.convo-running-more');

    const firstCs = getComputedStyle(first);
    const beforeCs = getComputedStyle(first, '::before');
    const whatCs = getComputedStyle(what);
    const sinceCs = getComputedStyle(since);

    const visibleChildren = [];
    for (const child of first.children) {
      const cs = getComputedStyle(child);
      const r = child.getBoundingClientRect();
      if (cs.display !== 'none' && cs.visibility !== 'hidden' && (r.width > 0 || r.height > 0)) {
        visibleChildren.push({ cls: child.className, rect: rectObj(r), scrollW: child.scrollWidth, clientW: child.clientWidth });
      }
    }

    results.push({
      id: c.id,
      head: rectObj(head.getBoundingClientRect()),
      headScrollW: head.scrollWidth,
      headClientW: head.clientWidth,
      sum: rectObj(sum.getBoundingClientRect()),
      first: rectObj(first.getBoundingClientRect()),
      firstDisplay: firstCs.display,
      firstScrollW: first.scrollWidth,
      firstClientW: first.clientWidth,
      beforeDisplay: beforeCs.display,
      beforeContent: beforeCs.content,
      whatDisplay: whatCs.display,
      what: rectObj(what.getBoundingClientRect()),
      sinceDisplay: sinceCs.display,
      since: rectObj(since.getBoundingClientRect()),
      visibleFirstChildren: visibleChildren,
      more: more ? rectObj(more.getBoundingClientRect()) : null,
      moreScrollW: more ? more.scrollWidth : 0,
      moreClientW: more ? more.clientWidth : 0,
    });
  }
  return results;
};
</script>
</head>
<body><div id="stage"></div></body>
</html>`

  const server = http.createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(html)
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port

  const profileDir = mkdtempSync(join(tmpdir(), 'corral-running-strip-'))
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

    const inside = (outer, inner, label) => {
      assert.ok(inner.left >= outer.left - 0.5, `${label}: left ${inner.left} < outer.left ${outer.left}`)
      assert.ok(inner.right <= outer.right + 0.5, `${label}: right ${inner.right} > outer.right ${outer.right}`)
      assert.ok(inner.top >= outer.top - 0.5, `${label}: top ${inner.top} < outer.top ${outer.top}`)
      assert.ok(inner.bottom <= outer.bottom + 0.5, `${label}: bottom ${inner.bottom} > outer.bottom ${outer.bottom}`)
    }
    const disjoint = (a, b, label) => {
      const overlapX = Math.min(a.right, b.right) - Math.max(a.left, b.left)
      const overlapY = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top)
      assert.ok(overlapX <= 0.5 || overlapY <= 0.5, `${label}: rectangles overlap by ${overlapX.toFixed(1)}x${overlapY.toFixed(1)}px`)
    }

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

    // Desktop viewport (1280px) so container widths 320/390/680/1000 are exercised
    // even when viewport @media (max-width: 640px) does NOT match.
    await setViewport(1280, 800, false)

    const widths = [320, 390, 680, 1000]
    for (const theme of ['light', 'dark']) {
      for (const w of widths) {
        const evalRes = await send('Runtime.evaluate', {
          expression: `window.__measureAt(${w}, ${JSON.stringify(theme)})`,
          returnByValue: true,
        })
        if (evalRes.exceptionDetails) {
          throw new Error(`Harness error (${theme}/${w}px): ${JSON.stringify(evalRes.exceptionDetails)}`)
        }
        for (const m of evalRes.result.value) {
          const tag = `${theme}/${w}px/${m.id}`

          // Header itself must not horizontally overflow
          assert.ok(m.headScrollW <= m.headClientW + 1, `${tag}: head overflows (${m.headScrollW} > ${m.headClientW})`)

          // Summary always visible and inside head
          assert.ok(m.sum.width > 30 && m.sum.height > 0, `${tag}: summary must remain visible`)
          inside(m.head, m.sum, `${tag} sum in head`)

          // Toggle button (when present) must stay complete, unclipped, inside head, disjoint from sum
          if (m.more) {
            assert.ok(m.more.width > 40 && m.more.height >= 20, `${tag}: toggle button must remain intact`)
            assert.ok(m.moreScrollW <= m.moreClientW + 1, `${tag}: toggle button text clipped`)
            inside(m.head, m.more, `${tag} more in head`)
            disjoint(m.sum, m.more, `${tag} sum vs more`)
          }

          // First-item slot checks
          const firstHasVisible = m.firstDisplay !== 'none' && m.visibleFirstChildren.length > 0
          const beforeVisible = m.firstDisplay !== 'none' && m.beforeDisplay !== 'none' && m.beforeContent !== 'none'
          if (firstHasVisible) {
            inside(m.head, m.first, `${tag} first in head`)
            disjoint(m.sum, m.first, `${tag} sum vs first`)
            if (m.more) disjoint(m.first, m.more, `${tag} first vs more`)
            assert.ok(
              m.firstScrollW <= m.firstClientW + 1,
              `${tag}: .convo-running-first overflows (${m.firstScrollW} > ${m.firstClientW})`,
            )
            for (const ch of m.visibleFirstChildren) {
              inside(m.first, ch.rect, `${tag} child(${ch.cls}) in first`)
              inside(m.head, ch.rect, `${tag} child(${ch.cls}) in head`)
              disjoint(m.sum, ch.rect, `${tag} sum vs child(${ch.cls})`)
              if (m.more) disjoint(ch.rect, m.more, `${tag} child(${ch.cls}) vs more`)
            }
            // Must not show duration without task name
            if (m.sinceDisplay !== 'none' && m.since.width > 0) {
              assert.ok(m.whatDisplay !== 'none' && m.what.width >= 16, `${tag}: duration shown without readable task name`)
            }
          } else {
            // No orphan middot when children are hidden
            assert.equal(beforeVisible, false, `${tag}: stray '·' must not show when first-item content is hidden`)
          }

          // Specific expectations for the reported EN long-summary scenario:
          if (m.id === 'en-long-many' && w === 1000) {
            assert.equal(firstHasVisible, true, `${tag}: first item should be visible at 1000px`)
          }
          if (m.id === 'en-long-many' && (w === 320 || w === 390 || w === 680)) {
            assert.equal(firstHasVisible, false, `${tag}: first item should hide as a whole when cramped at ${w}px`)
          }
        }
      }
    }
    ws.close()
    console.log('browser geometry checks: passed (4 widths x 2 themes x 3 scenarios)')
  } finally {
    try { proc.kill('SIGKILL') } catch {}
    server.close()
    try { rmSync(profileDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }) } catch {}
  }
}

const chromeBin = findChromium()
if (chromeBin && typeof WebSocket === 'function') {
  await runBrowserChecks(chromeBin)
} else {
  console.log('browser geometry checks: skipped (requires headless Chromium via CHROME_BIN + Node 22 WebSocket)')
}

console.log('runningStripLayout: all tests passed')
