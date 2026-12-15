// Regression tests for the three live-tested UX fixes (PR #110 follow-up):
// 1. Mobile relay indicator ("via <host>") stays reachable when context used === 0
//    (compact icon + truncated host in footer bar) and moves into the context popover
//    when context used > 0.
// 2. Mobile composer toolbar buttons never shrink below 36px touch targets across
//    320 / 360 / 390 / 430 viewports in both zh-CN and en (working + draft + mic).
// 3. SwitchToKeyDialog defers key generation to POST /api/hosts/install-key so
//    cancelling first-use host fingerprint confirmation leaves no orphan key.
import assert from 'node:assert/strict'
import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')
const termCss = readSrc('../src/styles/terminal.css')
const convoSrc = readSrc('../src/terminal/Conversation.tsx')
const hostEditSrc = readSrc('../src/pages/HostEdit.tsx')
const i18nSrc = readSrc('../src/i18n.ts')

// Extract every top-level / nested block matching a header (balanced braces).
function extractBlocks(css, header) {
  const blocks = []
  let from = 0
  while (true) {
    const idx = css.indexOf(header, from)
    if (idx < 0) break
    const open = css.indexOf('{', idx + header.length)
    assert.ok(open >= 0, `unopened block for ${header}`)
    let depth = 0
    let end = -1
    for (let i = open; i < css.length; i++) {
      if (css[i] === '{') depth++
      else if (css[i] === '}') {
        depth--
        if (depth === 0) {
          end = i
          break
        }
      }
    }
    assert.ok(end > open, `unclosed block for ${header}`)
    blocks.push(css.slice(open + 1, end))
    from = end + 1
  }
  return blocks
}

// ============================================================================
// 1. Mobile "via <host>" relay entry: reachable for both used=0 and used>0
// ============================================================================
{
  // Conversation.tsx: .has-ctx is attached strictly when used > 0, and both the
  // footer bar button (.convo-runs-via) and the popover button (.convo-runs-via-link)
  // open Subscriptions with { via: where }.
  assert.match(convoSrc, /'convo-runs' \+ \(used > 0 \? ' has-ctx' : ''\)/)
  assert.match(
    convoSrc,
    /<button[\s\S]*?className="convo-runs-item convo-runs-via"[\s\S]*?aria-label=\{t\('convo\.via',\s*\{\s*host:\s*where\s*\}\)\}[\s\S]*?onClick=\{\(\) => openSettingsModal\('subscriptions',\s*\{\s*via:\s*where\s*\}\)\}[\s\S]*?convo-runs-via-icon[\s\S]*?convo-runs-via-text[\s\S]*?convo-runs-via-host/,
    'footer .convo-runs-via button must render icon + full text + compact host and open /subscriptions?via=...',
  )
  assert.match(
    convoSrc,
    /className="convo-runs-row is-narrow-only is-narrow-via"[\s\S]*?className="convo-runs-via-link"[\s\S]*?openSettingsModal\('subscriptions',\s*\{\s*via:\s*where\s*\}\)/,
    'context popover must render clickable .convo-runs-via-link when used > 0',
  )

  const blocks380 = extractBlocks(termCss, '@container convo-dock (max-width: 380px)')
  assert.ok(blocks380.length >= 1, 'expected @container convo-dock (max-width: 380px) block')
  const narrow380 = blocks380.join('\n')

  // Must NEVER unconditionally hide .convo-runs-via at <= 380px: every selector
  // targeting .convo-runs-via with display: none must require .has-ctx.
  for (const m of narrow380.matchAll(/([^{};]+)\{([^}]*)\}/g)) {
    if (!/display:\s*none/.test(m[2])) continue
    for (const part of m[1].split(',')) {
      if (/\.convo-runs-via(?![\w-])/.test(part)) {
        assert.match(
          part,
          /\.has-ctx/,
          `@container convo-dock (max-width: 380px) must not unconditionally hide .convo-runs-via (found: ${part.trim()})`,
        )
      }
    }
  }

  // used > 0 (.has-ctx): hidden from footer bar and shown in context popover.
  assert.match(
    narrow380,
    /\.convo-runs\.has-ctx\s+\.convo-runs-via\s*\{\s*display:\s*none;\s*\}/,
    'used > 0 (.has-ctx) must hide footer .convo-runs-via at <= 380px',
  )
  assert.match(
    narrow380,
    /\.convo-runs-row\.is-narrow-only\s*\{\s*display:\s*flex;\s*\}/,
    'used > 0 (.has-ctx) must reveal .is-narrow-only row inside context popover at <= 380px',
  )

  // used === 0 (:not(.has-ctx)): stays visible in footer bar as compact icon + truncated host.
  assert.match(
    narrow380,
    /\.convo-runs:not\(\.has-ctx\)\s+\.convo-runs-via\s*\{[^}]*min-width:\s*36px;/,
    'used === 0 must keep footer .convo-runs-via visible with >= 36px touch width at <= 380px',
  )
  assert.match(
    narrow380,
    /\.convo-runs:not\(\.has-ctx\)\s+\.convo-runs-via-icon\s*\{\s*display:\s*inline-flex;\s*\}/,
    'used === 0 compact footer via must show relay icon',
  )
  assert.match(
    narrow380,
    /\.convo-runs:not\(\.has-ctx\)\s+\.convo-runs-via-text\s*\{\s*display:\s*none;\s*\}/,
    'used === 0 compact footer via must hide prefix text',
  )
  assert.match(
    narrow380,
    /\.convo-runs:not\(\.has-ctx\)\s+\.convo-runs-via-host\s*\{\s*display:\s*inline;\s*\}/,
    'used === 0 compact footer via must show truncated hostname',
  )

  // Every other narrow breakpoint that hides .convo-runs-via must also require .has-ctx.
  for (const m of termCss.matchAll(/([^{}@]+)\.convo-runs-via\s*\{([^}]*)\}/g)) {
    if (/display:\s*none/.test(m[2])) {
      assert.match(
        m[1],
        /\.has-ctx/,
        `any rule hiding .convo-runs-via must require .has-ctx (found: ${m[1].trim()}.convo-runs-via)`,
      )
    }
  }

  // Verify clickable entry availability matrix across mobile widths for both used=0 and used>0.
  const viaEntry = ({ used, dockW }) => {
    const hasCtx = used > 0
    const inBar = !(hasCtx && dockW <= 560)
    const barCompact = inBar && !hasCtx && dockW <= 380
    const inPopover = hasCtx && dockW <= 560
    return { inBar, barCompact, inPopover }
  }
  for (const dockW of [296, 336, 366, 406, 600]) {
    const z = viaEntry({ used: 0, dockW })
    assert.equal(z.inBar, true, `used=0 at dockW=${dockW} must show clickable bar entry`)
    assert.equal(z.inPopover, false, `used=0 at dockW=${dockW} has no context popover`)
    if (dockW <= 380) assert.equal(z.barCompact, true, `used=0 at dockW=${dockW} must use compact form`)

    const pos = viaEntry({ used: 12000, dockW })
    assert.equal(pos.inBar || pos.inPopover, true, `used>0 at dockW=${dockW} must have clickable entry`)
    if (dockW <= 560) {
      assert.equal(pos.inBar, false, `used>0 at narrow dockW=${dockW} moves via out of bar`)
      assert.equal(pos.inPopover, true, `used>0 at narrow dockW=${dockW} shows via in context popover`)
    }
  }
}

// ============================================================================
// 2. Mobile composer button non-shrinking & width budget across 320/360/390/430
// ============================================================================
{
  // Non-shrinking assertions on composer toolbar buttons and tooltip wrappers.
  assert.match(
    termCss,
    /\.composer-tools\s+\.icon-btn\s*\{[^}]*flex-shrink:\s*0;/,
    'composer toolbar icon buttons (+) must set flex-shrink: 0',
  )
  assert.match(
    termCss,
    /\.composer-send\s*\{[^}]*flex-shrink:\s*0;/,
    '.composer-send must set flex-shrink: 0',
  )
  assert.match(
    termCss,
    /\.composer-send\.is-labeled\s*\{[^}]*min-width:\s*36px;[^}]*flex-shrink:\s*0;/,
    '.composer-send.is-labeled must enforce min-width >= 36px and flex-shrink: 0',
  )
  assert.match(
    termCss,
    /\.composer-tip-wrap\s*\{[^}]*flex-shrink:\s*0;/,
    '.composer-tip-wrap must set flex-shrink: 0',
  )
  assert.match(
    termCss,
    /\.speech-mic-btn\s*\{[^}]*flex:\s*none;[^}]*min-width:\s*44px;/,
    '.speech-mic-btn must not shrink below 44px',
  )

  // @container convo-dock (max-width: 460px) must NOT hide .composer-send-label
  // (which previously collapsed primary .composer-send.is-labeled to a ~21px oval).
  const blocks460 = extractBlocks(termCss, '@container convo-dock (max-width: 460px)')
  assert.ok(blocks460.length >= 1, 'expected @container convo-dock (max-width: 460px) block')
  const narrow460 = blocks460.join('\n')
  assert.doesNotMatch(
    narrow460,
    /\.composer-send-label\s*\{\s*display:\s*none/,
    '@container convo-dock (max-width: 460px) must not hide .composer-send-label',
  )
  assert.match(
    narrow460,
    /\.composer-send\s*\{[^}]*min-width:\s*36px;/,
    'narrow .composer-send must enforce >= 36px touch width',
  )

  // @media (pointer: coarse) must restore pill padding/background-clip for ALL
  // .convo-dock .composer-send.is-labeled buttons (both primary and alt).
  assert.match(
    termCss,
    /\.convo-dock\s+\.composer-send\.is-labeled,\s*\.convo-dock\s+\.composer-send\.is-labeled:hover\s*\{[^}]*min-width:\s*36px;[^}]*background-clip:\s*border-box;/,
    'coarse pointer .convo-dock .composer-send.is-labeled must keep pill padding and border-box clip',
  )

  // @media (pointer: coarse) and (max-width: 899.98px) must NOT force is-alt.is-labeled
  // to a 44px circle while its short label is still visible.
  const coarse899 = extractBlocks(termCss, '@media (pointer: coarse) and (max-width: 899.98px)').join('\n')
  assert.doesNotMatch(
    coarse899,
    /border-radius:\s*50%/,
    '@media (pointer: coarse) and (max-width: 899.98px) must not force labeled alt button into a circle while text is visible',
  )

  // @container convo-dock (max-width: 360px) collapses alt cleanly: hides BOTH full
  // and short labels before shrinking to an icon circle >= 36px (44px on coarse).
  const blocks360 = extractBlocks(termCss, '@container convo-dock (max-width: 360px)')
  assert.ok(blocks360.length >= 2, 'expected fine and coarse @container convo-dock (max-width: 360px) blocks')
  const narrow360 = blocks360.join('\n')
  assert.match(
    narrow360,
    /\.composer-send\.is-alt\.is-labeled\s+\.composer-send-label-short\s*\{\s*display:\s*none;\s*\}/,
    'at <= 360px dock width, alt short label must hide before switching to circular icon button',
  )
  assert.match(
    narrow360,
    /\.composer-send\.is-alt\.is-labeled\s*\{[^}]*width:\s*36px;\s*min-width:\s*36px;/,
    'at <= 360px dock width, collapsed alt icon button must be >= 36px',
  )
  assert.match(
    narrow360,
    /\.convo-dock\s+\.composer-send\.is-alt\.is-labeled[^}]*width:\s*44px;\s*min-width:\s*44px;/,
    'at <= 360px dock width on coarse pointer, collapsed alt icon button must be 44px',
  )

  // Verify worst-case zh-CN and en button widths fit without overflow at 320, 360, 390, 430.
  const readI18n = (key) => {
    const matches = [...i18nSrc.matchAll(new RegExp(`'${key.replace(/\./g, '\\.')}':\\s*'([^']+)'`, 'g'))].map((m) => m[1])
    assert.equal(matches.length, 2, `expected zh and en entries for ${key}`)
    return { zh: matches[0], en: matches[1] }
  }
  const labels = {
    sendQueue: readI18n('convo.sendQueue'),
    sendSteer: readI18n('convo.sendSteer'),
    queueAfterShort: readI18n('convo.queueAfterShort'),
    claudeSendNowShort: readI18n('convo.claudeSendNowShort'),
    agySendNowShort: readI18n('convo.agySendNowShort'),
  }
  // Conservative upper-bound text width estimate at 12px UI font (12px/CJK char, 7.2px/Latin char).
  const estTextPx = (s) => [...s].reduce((sum, ch) => sum + (ch.charCodeAt(0) > 127 ? 12.5 : 7.2), 0)
  const estPillPx = (s) => Math.max(36, Math.ceil(16 + 15 + 4 + estTextPx(s))) // 8px*2 pad + 15px icon + 4px gap + text

  for (const viewport of [320, 360, 390, 430]) {
    const dockW = viewport - 24 // 12px left + 12px right .convo-dock padding
    const toolsInnerW = dockW - 2 - 8 // 2px border + 8px tools horizontal padding
    const altCollapsed = dockW <= 360
    for (const lang of ['zh', 'en']) {
      for (const [altText, priText] of [
        [labels.queueAfterShort[lang], labels.sendSteer[lang]], // Codex
        [labels.claudeSendNowShort[lang], labels.sendQueue[lang]], // Claude
        [labels.agySendNowShort[lang], labels.sendQueue[lang]], // Antigravity
      ]) {
        const plusW = 40 // coarse .icon-btn
        const micW = 44 // .speech-mic-btn
        const altW = altCollapsed ? 44 : estPillPx(altText)
        const stopW = 44 // coarse .composer-send.is-stop
        const priW = estPillPx(priText)
        const gaps = 12 // 4 * 2px gap + 2 * 2px margin-left
        const total = plusW + micW + altW + stopW + priW + gaps
        assert.ok(altW >= 36 && stopW >= 36 && priW >= 36, `every action button >= 36px at ${viewport}px (${lang})`)
        assert.ok(
          total <= toolsInnerW,
          `composer toolbar overflow at ${viewport}px (${lang}: "${altText}" + "${priText}"): ${total}px > ${toolsInnerW}px`,
        )
      }
    }
  }
}

// ============================================================================
// 3. SwitchToKeyDialog defers key creation until after host fingerprint check
// ============================================================================
{
  const start = hostEditSrc.indexOf('function SwitchToKeyDialog(')
  const end = hostEditSrc.indexOf('const fieldMessages:', start)
  assert.ok(start > 0 && end > start, 'expected SwitchToKeyDialog in HostEdit.tsx')
  const dlgSrc = hostEditSrc.slice(start, end)

  assert.doesNotMatch(
    dlgSrc,
    /\/api\/credentials/,
    'SwitchToKeyDialog must NOT pre-create a key via POST /api/credentials before fingerprint confirmation',
  )
  assert.match(
    dlgSrc,
    /generate_key_name:\s*generatedKeyName\(hostName\)/,
    'SwitchToKeyDialog must pass generate_key_name to POST /api/hosts/install-key',
  )
  assert.match(
    dlgSrc,
    /if\s*\(generateNew && r\.credential\)\s*\{\s*onKeyCreated\(r\.credential\)\s*\}/,
    'SwitchToKeyDialog must only record a newly created key after the server returns r.credential',
  )
}

// ============================================================================
// 4. Real headless Chromium geometry checks at 320, 360, 390, and 430px
//    (zh-CN + en, light + dark, coarse touch + fine pointer, used=0 + used>0)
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

async function runBrowserGeometryChecks(bin) {
  const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
  const fullTermCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')

  const html = `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${fullTermCss}</style>
<style>
  html, body { margin: 0; padding: 0; width: 100%; background: var(--term-bg, #fff); }
  #root { width: 100%; box-sizing: border-box; }
</style>
<script>
const SVG_PLUS = '<svg width="20" height="20" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 5v14M5 12h14" stroke="currentColor" stroke-width="2"/></svg>';
const SVG_MIC = '<svg width="17" height="17" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="6" fill="none" stroke="currentColor" stroke-width="2"/></svg>';
const SVG_ALT = '<svg width="15" height="15" viewBox="0 0 24 24" aria-hidden="true"><path d="M4 6h16M4 12h10M4 18h10" stroke="currentColor" stroke-width="2"/></svg>';
const SVG_STOP = '<svg width="14" height="14" viewBox="0 0 24 24" aria-hidden="true"><rect x="5" y="5" width="14" height="14" fill="currentColor"/></svg>';
const SVG_UP = '<svg width="15" height="15" viewBox="0 0 24 24" aria-hidden="true"><path d="M12 19V5M5 12l7-7 7 7" fill="none" stroke="currentColor" stroke-width="2"/></svg>';
const SVG_WAY = '<svg width="13" height="13" class="convo-runs-via-icon" viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="4" fill="none" stroke="currentColor" stroke-width="2"/></svg>';

function rectObj(el) {
  const r = el.getBoundingClientRect();
  return { left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, height: r.height };
}

window.__measureLiveFixes = function(cfg) {
  const root = document.getElementById('root');
  root.className = 'term-root ' + cfg.theme;
  root.innerHTML =
    '<div class="convo-dock">' +
      '<div class="composer">' +
        '<div class="composer-box">' +
          '<textarea class="composer-input" rows="2">Second message while working</textarea>' +
          '<div class="composer-tools">' +
            '<span class="composer-plus"><button type="button" class="icon-btn" id="btn-plus">' + SVG_PLUS + '</button></span>' +
            '<span class="composer-tools-full"><button type="button" class="icon-btn">F</button></span>' +
            '<button type="button" class="speech-mic-btn" id="btn-mic"><span class="speech-mic-face">' + SVG_MIC + '</span></button>' +
            '<div class="spacer"></div>' +
            '<span class="composer-tip-wrap">' +
              '<button type="button" class="composer-send is-alt is-labeled" id="btn-alt">' +
                SVG_ALT +
                '<span class="composer-send-label composer-send-label-full">' + cfg.altFull + '</span>' +
                '<span class="composer-send-label composer-send-label-short">' + cfg.altShort + '</span>' +
              '</button>' +
            '</span>' +
            '<button type="button" class="composer-send is-stop" id="btn-stop">' + SVG_STOP + '</button>' +
            '<span class="composer-tip-wrap">' +
              '<button type="button" class="composer-send is-labeled" id="btn-pri">' +
                SVG_UP +
                '<span class="composer-send-label">' + cfg.priLabel + '</span>' +
              '</button>' +
            '</span>' +
          '</div>' +
        '</div>' +
        '<div class="convo-runs' + (cfg.used > 0 ? ' has-ctx' : '') + '">' +
          '<button type="button" class="convo-runs-item convo-runs-mode is-switch"><span class="convo-runs-mode-name">' + cfg.modeLabel + '</span></button>' +
          '<span class="spacer"></span>' +
          '<button type="button" class="convo-runs-item convo-runs-model is-switch"><span class="convo-runs-model-label"><span class="convo-runs-model-name">GPT-6.3-Astra</span></span></button>' +
          '<button type="button" class="convo-runs-item convo-runs-effort is-switch">' + cfg.effortLabel + '</button>' +
          '<button type="button" class="convo-runs-item convo-runs-via" id="btn-via">' +
            SVG_WAY +
            '<span class="convo-runs-via-text">' + cfg.viaFull + '</span>' +
            '<span class="convo-runs-via-host">' + cfg.viaHost + '</span>' +
          '</button>' +
          (cfg.used > 0 ? '<button type="button" class="convo-runs-item convo-runs-ctx" id="btn-ctx">12k</button>' : '') +
        '</div>' +
      '</div>' +
    '</div>' +
    (cfg.used > 0
      ? '<div class="convo-runs-pop is-portal is-sheet is-dock-narrow-via" id="pop-ctx">' +
          '<section class="convo-pop-sec">' +
            '<div class="convo-runs-row is-narrow-only is-narrow-via" id="pop-via-row">' +
              '<span>' + cfg.viaRowLabel + '</span>' +
              '<button type="button" class="convo-runs-via-link" id="pop-via-link">' + cfg.viaHost + '</button>' +
            '</div>' +
          '</section>' +
        '</div>'
      : '');

  const dock = root.querySelector('.convo-dock');
  const dockCS = getComputedStyle(dock);
  const dockContentW = dock.clientWidth - (parseFloat(dockCS.paddingLeft) || 0) - (parseFloat(dockCS.paddingRight) || 0);
  const tools = root.querySelector('.composer-tools');
  const runs = root.querySelector('.convo-runs');
  const plus = document.getElementById('btn-plus');
  const mic = document.getElementById('btn-mic');
  const alt = document.getElementById('btn-alt');
  const stop = document.getElementById('btn-stop');
  const pri = document.getElementById('btn-pri');
  const via = document.getElementById('btn-via');
  const viaIcon = via.querySelector('.convo-runs-via-icon');
  const viaText = via.querySelector('.convo-runs-via-text');
  const viaHost = via.querySelector('.convo-runs-via-host');
  const ctxBtn = document.getElementById('btn-ctx');
  const popViaRow = document.getElementById('pop-via-row');
  const popViaLink = document.getElementById('pop-via-link');
  const altShortEl = alt.querySelector('.composer-send-label-short');
  const priLabelEl = pri.querySelector('.composer-send-label');

  return {
    dockContentW,
    coarse: matchMedia('(pointer: coarse)').matches,
    toolsRect: rectObj(tools),
    toolsScrollW: tools.scrollWidth,
    toolsClientW: tools.clientWidth,
    runsRect: rectObj(runs),
    runsScrollW: runs.scrollWidth,
    runsClientW: runs.clientWidth,
    buttons: {
      plus: rectObj(plus),
      mic: rectObj(mic),
      alt: rectObj(alt),
      stop: rectObj(stop),
      pri: rectObj(pri),
    },
    altShortDisplay: getComputedStyle(altShortEl).display,
    altShortRect: rectObj(altShortEl),
    priLabelDisplay: getComputedStyle(priLabelEl).display,
    priLabelRect: rectObj(priLabelEl),
    viaDisplay: getComputedStyle(via).display,
    viaRect: rectObj(via),
    viaIconDisplay: getComputedStyle(viaIcon).display,
    viaTextDisplay: getComputedStyle(viaText).display,
    viaHostDisplay: getComputedStyle(viaHost).display,
    ctxRect: ctxBtn ? rectObj(ctxBtn) : null,
    popViaRowDisplay: popViaRow ? getComputedStyle(popViaRow).display : null,
    popViaLinkRect: popViaLink ? rectObj(popViaLink) : null,
  };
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

  const proc = spawn(
    bin,
    [
      '--headless',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--remote-debugging-port=0',
      'about:blank',
    ],
    { stdio: ['ignore', 'ignore', 'pipe'] },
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

    const scenarios = [
      {
        id: 'zh-codex',
        modeLabel: '需要时询问',
        effortLabel: '中',
        viaFull: '走 relay-proxy.example.com',
        viaHost: 'relay-proxy.example.com',
        viaRowLabel: '请求发往',
        altFull: '这一轮之后发',
        altShort: '排队',
        priLabel: '插话',
      },
      {
        id: 'en-codex',
        modeLabel: 'Ask when needed',
        effortLabel: 'Med',
        viaFull: 'via relay-proxy.example.com',
        viaHost: 'relay-proxy.example.com',
        viaRowLabel: 'Requests go to',
        altFull: 'After this turn',
        altShort: 'Queue',
        priLabel: 'Steer',
      },
      {
        id: 'en-claude',
        modeLabel: 'Ask when needed',
        effortLabel: 'High',
        viaFull: 'via relay-proxy.example.com',
        viaHost: 'relay-proxy.example.com',
        viaRowLabel: 'Requests go to',
        altFull: 'Interrupt and send',
        altShort: 'Interrupt',
        priLabel: 'Queue',
      },
    ]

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

    for (const mobile of [true, false]) {
      await send('Emulation.setTouchEmulationEnabled', mobile ? { enabled: true, maxTouchPoints: 5 } : { enabled: false })
      for (const width of [320, 360, 390, 430]) {
        await setViewport(width, 844, mobile)
        for (const theme of ['light', 'dark']) {
          for (const used of [0, 12000]) {
            for (const sc of scenarios) {
              const evalRes = await send('Runtime.evaluate', {
                expression: `window.__measureLiveFixes(${JSON.stringify({ ...sc, theme, used })})`,
                returnByValue: true,
              })
              if (evalRes.exceptionDetails) {
                throw new Error(`Harness error: ${JSON.stringify(evalRes.exceptionDetails)}`)
              }
              const m = evalRes.result.value
              const tag = `${mobile ? 'touch' : 'mouse'}/${theme}/${width}px/used=${used}/${sc.id}`

              // Issue 2 geometry: toolbar has no horizontal overflow, every button >= 36px
              // (no squished 15px arrow!), no wrapping, no overlap, all inside tools box.
              assert.ok(m.toolsScrollW <= m.toolsClientW + 1, `${tag}: .composer-tools overflow (${m.toolsScrollW} > ${m.toolsClientW})`)
              const ordered = [
                ['plus', m.buttons.plus],
                ['mic', m.buttons.mic],
                ['alt', m.buttons.alt],
                ['stop', m.buttons.stop],
                ['pri', m.buttons.pri],
              ]
              for (const [name, r] of ordered) {
                assert.ok(r.width >= 35.5, `${tag}: ${name} width ${r.width.toFixed(1)}px < 36px`)
                assert.ok(r.height >= 31.5 && r.height <= 45, `${tag}: ${name} height ${r.height.toFixed(1)}px out of single-row bounds`)
                assert.ok(r.left >= m.toolsRect.left - 1, `${tag}: ${name} left ${r.left} < tools.left ${m.toolsRect.left}`)
                assert.ok(r.right <= m.toolsRect.right + 1, `${tag}: ${name} right ${r.right} > tools.right ${m.toolsRect.right}`)
              }
              for (let i = 0; i < ordered.length - 1; i++) {
                const [na, a] = ordered[i]
                const [nb, b] = ordered[i + 1]
                assert.ok(a.right <= b.left + 1, `${tag}: ${na} (right=${a.right.toFixed(1)}) overlaps ${nb} (left=${b.left.toFixed(1)})`)
              }
              if (m.altShortDisplay !== 'none') {
                assert.ok(m.altShortRect.height <= 22, `${tag}: alt short label wrapped (h=${m.altShortRect.height})`)
              }
              if (m.priLabelDisplay !== 'none') {
                assert.ok(m.priLabelRect.height <= 22, `${tag}: primary label wrapped (h=${m.priLabelRect.height})`)
              }

              // Issue 1 geometry: relay entry clickable for BOTH used=0 and used>0.
              if (used === 0) {
                assert.notEqual(m.viaDisplay, 'none', `${tag}: used=0 must keep .convo-runs-via visible in footer bar`)
                assert.ok(m.viaRect.width >= 35.5, `${tag}: used=0 .convo-runs-via width ${m.viaRect.width.toFixed(1)}px < 36px`)
                assert.ok(m.viaRect.height >= 20, `${tag}: used=0 .convo-runs-via height ${m.viaRect.height.toFixed(1)}px too small`)
                assert.ok(m.runsScrollW <= m.runsClientW + 1, `${tag}: .convo-runs overflows (${m.runsScrollW} > ${m.runsClientW})`)
                if (m.dockContentW <= 380) {
                  assert.notEqual(m.viaIconDisplay, 'none', `${tag}: compact via must display icon`)
                  assert.equal(m.viaTextDisplay, 'none', `${tag}: compact via must hide full text`)
                  assert.notEqual(m.viaHostDisplay, 'none', `${tag}: compact via must show truncated host`)
                }
              } else {
                assert.equal(m.viaDisplay, 'none', `${tag}: used>0 at narrow width hides footer .convo-runs-via`)
                assert.ok(m.ctxRect && m.ctxRect.width > 0, `${tag}: used>0 must show context button`)
                assert.equal(m.popViaRowDisplay, 'flex', `${tag}: used>0 must expose .is-narrow-via row in context popover`)
                assert.ok(m.popViaLinkRect && m.popViaLinkRect.width > 20 && m.popViaLinkRect.height > 12, `${tag}: popover via link must be clickable`)
              }
            }
          }
        }
      }
    }
    ws.close()
    console.log('browser geometry checks: passed (2 pointer modes x 4 widths x 2 themes x 2 ctx states x 3 locales/agents)')
  } finally {
    proc.kill('SIGKILL')
    server.close()
  }
}

const chromeBin = findChromium()
if (chromeBin && typeof WebSocket === 'function') {
  await runBrowserGeometryChecks(chromeBin)
} else {
  console.log('browser geometry checks: skipped (requires headless Chromium + Node 22 WebSocket)')
}

console.log('ux12-live-fixes regression tests: all passed')
