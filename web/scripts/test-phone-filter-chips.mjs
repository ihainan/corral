import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

function loadTs(rel) {
  const srcPath = fileURLToPath(new URL(rel, import.meta.url))
  const src = readFileSync(srcPath, 'utf8')
  const { outputText } = ts.transpileModule(src, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  })
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`)
}

// ============================================================================
// 1. Unit tests: status filter chip visibility rule (consistent waiting & unseen)
// ============================================================================
const agentOrder = await loadTs('../src/terminal/agentOrder.ts')
const filterStripMod = await loadTs('../src/terminal/filterStrip.ts')
const { buildStatusFilterChips, buildHostFilterChips } = agentOrder
const { computeHorizontalFade, filterFadeClassName } = filterStripMod

{
  // Neither waiting nor unseen when counts are 0 and unselected.
  assert.deepEqual(buildStatusFilterChips(0, 0, 'all'), [], '0 waiting & 0 unseen renders no status chips')

  // Waiting = 0 MUST NOT render when unselected, even when unseen > 0.
  assert.deepEqual(
    buildStatusFilterChips(0, 2, 'all'),
    [{ id: 'unseen', count: 2, active: false }],
    '0 waiting must be hidden when not selected, matching unseen rule',
  )

  // Waiting = 0 stays visible ONLY when currently selected so user can turn it off.
  assert.deepEqual(
    buildStatusFilterChips(0, 2, 'waiting'),
    [
      { id: 'waiting', count: 0, active: true },
      { id: 'unseen', count: 2, active: false },
    ],
    'selected waiting chip stays visible even when count is 0',
  )

  // Unseen = 0 is hidden when unselected, visible only when selected.
  assert.deepEqual(
    buildStatusFilterChips(3, 0, 'all'),
    [{ id: 'waiting', count: 3, active: false }],
    '0 unseen hidden when unselected',
  )
  assert.deepEqual(
    buildStatusFilterChips(3, 0, 'unseen'),
    [
      { id: 'waiting', count: 3, active: false },
      { id: 'unseen', count: 0, active: true },
    ],
    'selected unseen chip stays visible even when count is 0',
  )

  // Both > 0 renders waiting first, then unseen.
  assert.deepEqual(
    buildStatusFilterChips(2, 4, 'all'),
    [
      { id: 'waiting', count: 2, active: false },
      { id: 'unseen', count: 4, active: false },
    ],
    'both counts > 0 renders waiting before unseen',
  )

  // Independent host filter chip builder still requires >= 2 hosts.
  const singleHostRows = [
    { key: 's1:p1', title: 'A', where: 'h1', hostId: 1, hostName: 'host-a', status: 'done', current: false, onPick: () => {} },
    { key: 's1:p2', title: 'B', where: 'h1', hostId: 1, hostName: 'host-a', status: 'idle', current: false, onPick: () => {} },
  ]
  assert.deepEqual(buildHostFilterChips(singleHostRows), [])

  // Horizontal scroll fade state logic.
  assert.deepEqual(computeHorizontalFade(0, 300, 280), { left: false, right: false }, 'no fade when content fits')
  assert.deepEqual(computeHorizontalFade(0, 300, 301), { left: false, right: false }, 'no fade within 1px subpixel tolerance')
  assert.deepEqual(computeHorizontalFade(0, 300, 480), { left: false, right: true }, 'right fade only at scroll start')
  assert.deepEqual(computeHorizontalFade(40, 300, 480), { left: true, right: true }, 'both fades when scrolled in middle')
  assert.deepEqual(computeHorizontalFade(180, 300, 480), { left: true, right: false }, 'left fade only at scroll end')
  assert.deepEqual(computeHorizontalFade(179.5, 300, 480), { left: true, right: false }, 'right fade clears within 1px of end')
  assert.equal(filterFadeClassName({ left: false, right: false }), '')
  assert.equal(filterFadeClassName({ left: false, right: true }), ' fade-r')
  assert.equal(filterFadeClassName({ left: true, right: true }), ' fade-l fade-r')
  assert.equal(filterFadeClassName({ left: true, right: false }), ' fade-l')
}

// ============================================================================
// 2. Static wiring & regression guards
// ============================================================================
{
  const chatSrc = readFileSync(join(webDir, 'src/pages/AgentsChat.tsx'), 'utf8')
  const convoSrc = readFileSync(join(webDir, 'src/terminal/Conversation.tsx'), 'utf8')
  const filterStripSrc = readFileSync(join(webDir, 'src/terminal/filterStrip.ts'), 'utf8')
  const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
  const i18nSrc = readFileSync(join(webDir, 'src/i18n.ts'), 'utf8')

  // PhoneList uses buildStatusFilterChips and passes statusFilters into AgentList (no square agents-phone-mine buttons).
  assert.match(chatSrc, /buildStatusFilterChips\(waitingCount,\s*unseenCount,\s*phoneFilter\)/)
  assert.match(chatSrc, /statusFilters=\{statusFilters\}/)
  assert.doesNotMatch(chatSrc, /agents-phone-mine/, 'old square phone filter button class must be removed')
  assert.doesNotMatch(chatSrc, /agents-phone-filters/, 'old separate phone filter row must be removed')

  // AgentList wires the shared filterStrip module for fade + focus reveal and separates status/host groups cleanly.
  assert.match(convoSrc, /import \{ attachFilterStrip, revealFocusedFilterChip \} from '\.\/filterStrip'/)
  assert.match(convoSrc, /className=\{'convo-host-filters' \+ filterFade\}/)
  assert.match(convoSrc, /attachFilterStrip\(el,\s*\{/)
  assert.match(convoSrc, /revealFocusedFilterChip\(e\.target\)/)
  assert.match(convoSrc, /\{hasStatusFilters && hasHostFilters && \(\s*<span className="convo-filter-sep" aria-hidden="true" \/>\s*\)\}/)
  // "All" host chip only resets hostFilter (independent status x host semantics preserved).
  assert.match(convoSrc, /onClick=\{\(\) => setHostFilter\(null\)\}/)

  // Shared filterStrip module implements scroll listener + ResizeObserver + scrollIntoView nearest.
  assert.match(filterStripSrc, /el\.addEventListener\('scroll',\s*update,\s*\{\s*passive:\s*true\s*\}\)/)
  assert.match(filterStripSrc, /new ResizeObserver\(update\)/)
  assert.match(filterStripSrc, /chip\.scrollIntoView\(\{\s*inline:\s*'nearest',\s*block:\s*'nearest'\s*\}\)/)

  // Dead CSS classes removed, unified pill class keeps tabular-nums, and fade masks + scroll-padding are defined.
  assert.doesNotMatch(termCss, /\.agents-phone-mine\b/)
  assert.doesNotMatch(termCss, /\.agents-phone-filters\b/)
  assert.match(termCss, /\.convo-host-chip\s*\{[^}]*font-variant-numeric:\s*tabular-nums;/)
  assert.match(termCss, /\.convo-host-filters\s*\{[^}]*scroll-padding-inline:\s*28px;/)
  assert.match(termCss, /\.convo-host-filters\.fade-r\s*\{[^}]*mask-image:\s*linear-gradient\(/)
  assert.match(termCss, /\.convo-host-filters\.fade-l\s*\{[^}]*mask-image:\s*linear-gradient\(/)
  assert.match(termCss, /\.convo-host-filters\.fade-l\.fade-r\s*\{[^}]*mask-image:\s*linear-gradient\(/)

  // Bilingual aria-label for status filter group.
  assert.match(i18nSrc, /'agents\.statusFilter\.label':\s*'按状态筛选'/)
  assert.match(i18nSrc, /'agents\.statusFilter\.label':\s*'Filter by status'/)
}

// ============================================================================
// 3. Real headless Chromium layout, alignment, touch-target & contrast checks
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
  const filterStripJs = ts.transpileModule(readFileSync(join(webDir, 'src/terminal/filterStrip.ts'), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const shotsDir = process.env.PHONECHIPS_SHOTS_DIR || ''
  if (shotsDir) mkdirSync(shotsDir, { recursive: true })

  const SVG_SEARCH = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75"><line x1="3" y1="6" x2="21" y2="6"/><line x1="6" y1="12" x2="18" y2="12"/><line x1="10" y1="18" x2="14" y2="18"/></svg>'
  const SVG_ORDER = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75"><path d="M7 16V4m0 0L3 8m4-4 4 4M17 8v12m0 0 4-4m-4 4-4-4"/></svg>'
  const SVG_SEND = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85"><line x1="22" y1="2" x2="11" y2="13"/><polygon points="22 2 15 22 11 13 2 9 22 2"/></svg>'
  const SVG_PLUS = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><line x1="12" y1="5" x2="12" y2="19"/><line x1="5" y1="12" x2="19" y2="12"/></svg>'

  const html = `<!doctype html>
<html>
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}</style>
<style>
  html, body { margin: 0; padding: 0; height: 100%; }
  .stage { width: 100%; height: 100vh; display: flex; flex-direction: column; background: var(--term-bg); color: var(--term-fg); }
  .desk-stage { width: 100%; height: 100vh; display: flex; background: var(--term-bg); color: var(--term-fg); }
  .desk-main { flex: 1; background: var(--term-bg); }
</style>
<script type="module">
import { attachFilterStrip, syncFilterStripFade } from '/filterStrip.js';
window.__filterStrip = { attachFilterStrip, syncFilterStripFade };
</script>
<script>
const SVG_SEARCH = ${JSON.stringify(SVG_SEARCH)};
const SVG_ORDER = ${JSON.stringify(SVG_ORDER)};
const SVG_SEND = ${JSON.stringify(SVG_SEND)};
const SVG_PLUS = ${JSON.stringify(SVG_PLUS)};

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

// Compute effective touch hit box of a .convo-host-chip including its ::after pseudo-element,
// clipped vertically to the scrollable .convo-host-filters container (since overflow-x: auto
// computes overflow-y: auto and clips hit-testing vertically to its box).
function chipHitRect(chip, stripEl) {
  const cr = chip.getBoundingClientRect();
  const cs = getComputedStyle(chip);
  const bl = parseFloat(cs.borderLeftWidth) || 0;
  const br = parseFloat(cs.borderRightWidth) || 0;
  const bt = parseFloat(cs.borderTopWidth) || 0;
  const bb = parseFloat(cs.borderBottomWidth) || 0;
  const padLeft = cr.left + bl;
  const padRight = cr.right - br;
  const padTop = cr.top + bt;
  const padBottom = cr.bottom - bb;

  const after = getComputedStyle(chip, '::after');
  let hitLeft = cr.left, hitRight = cr.right, hitTop = cr.top, hitBottom = cr.bottom;
  if (after.content && after.content !== 'none' && after.position === 'absolute') {
    const aL = parseFloat(after.left);
    const aR = parseFloat(after.right);
    const aT = parseFloat(after.top);
    const aB = parseFloat(after.bottom);
    if (Number.isFinite(aL) && Number.isFinite(aR)) {
      hitLeft = Math.min(hitLeft, padLeft + aL);
      hitRight = Math.max(hitRight, padRight - aR);
    }
    if (Number.isFinite(aT) && Number.isFinite(aB)) {
      hitTop = Math.min(hitTop, padTop + aT);
      hitBottom = Math.max(hitBottom, padBottom - aB);
    }
  }
  const sr = stripEl.getBoundingClientRect();
  const effTop = Math.max(hitTop, sr.top);
  const effBottom = Math.min(hitBottom, sr.bottom);
  return {
    left: hitLeft,
    right: hitRight,
    top: effTop,
    bottom: effBottom,
    width: hitRight - hitLeft,
    height: effBottom - effTop,
    unclippedTop: hitTop,
    unclippedBottom: hitBottom,
  };
}

function sampleRows(isZh) {
  return '<div class="convo-list-groups">' +
    '<div class="convo-list-group">' +
      '<div class="convo-list-head">' + (isZh ? '进行中' : 'Running') + ' <span>2</span></div>' +
      '<div class="convo-list-item"><button type="button" class="convo-list-row"><span class="convo-list-text"><span class="convo-list-line"><span class="convo-list-title">build-pipeline-refactor</span><span class="convo-list-when"><span class="convo-list-sdot is-done"></span><span class="convo-list-when-t">2m</span></span></span><span class="convo-list-sub"><span class="convo-list-where">host-a · ~/work/corral</span></span></span></button></div>' +
      '<div class="convo-list-item"><button type="button" class="convo-list-row"><span class="convo-list-text"><span class="convo-list-line"><span class="convo-list-title">audit-log-cleanup</span><span class="convo-list-when"><span class="convo-list-sdot is-done"></span><span class="convo-list-when-t">5m</span></span></span><span class="convo-list-sub"><span class="convo-list-where">Home Services · ~/srv</span></span></span></button></div>' +
    '</div>' +
  '</div>';
}

function toolbarHtml(isZh) {
  const ph = isZh ? '筛选智能体' : 'Filter agents';
  return '<div class="list-toolbar">' +
    '<label class="list-search"><span class="list-search-icon">' + SVG_SEARCH + '</span><input type="search" placeholder="' + ph + '" /></label>' +
    '<div class="list-toolbar-end">' +
      '<button type="button" class="icon-btn list-order-btn">' + SVG_ORDER + '</button>' +
      '<button type="button" class="icon-btn list-broadcast-btn">' + SVG_SEND + '</button>' +
      '<button type="button" class="icon-btn list-new-btn">' + SVG_PLUS + '</button>' +
    '</div>' +
  '</div>';
}

function filterStripHtml(isZh, variant) {
  if (variant === 'none') return '';
  const allLbl = isZh ? '全部' : 'All';
  const statusGroup = (variant === 'both' || variant === 'both-unseen-only' || variant === 'status-only')
    ? '<div class="convo-filter-group" role="group" aria-label="' + (isZh ? '按状态筛选' : 'Filter by status') + '">' +
        (variant === 'both-unseen-only'
          ? '<button type="button" class="convo-host-chip is-on" id="status-chip-primary" aria-pressed="true">' + (isZh ? '完成未看 2' : 'Unseen 2') + '</button>'
          : '<button type="button" class="convo-host-chip is-on" id="status-chip-primary" aria-pressed="true">' + (isZh ? '等你处理 2' : 'Needs you 2') + '</button>' +
            '<button type="button" class="convo-host-chip" aria-pressed="false">' + (isZh ? '完成未看 3' : 'Unseen 3') + '</button>') +
      '</div>'
    : '';
  const hostGroup = (variant === 'both' || variant === 'both-unseen-only' || variant === 'host-only')
    ? '<div class="convo-filter-group" role="tablist" aria-label="' + (isZh ? '按主机筛选' : 'Filter by host') + '">' +
        '<button type="button" role="tab" aria-selected="true" class="convo-host-chip is-on" id="host-chip-all"><span>' + allLbl + '</span></button>' +
        '<button type="button" role="tab" aria-selected="false" class="convo-host-chip has-pending"><span class="convo-host-dot is-done"></span><span class="convo-host-chip-name">host-a</span></button>' +
        '<button type="button" role="tab" aria-selected="false" class="convo-host-chip"><span class="convo-host-chip-name">Home Services</span></button>' +
        '<button type="button" role="tab" aria-selected="false" class="convo-host-chip has-pending" id="host-chip-long" title="staging-worker-very-long-hostname-02"><span class="convo-host-dot is-blocked"></span><span class="convo-host-chip-name">staging-worker-very-long-hostname-02</span></button>' +
      '</div>'
    : '';
  const sep = (statusGroup && hostGroup) ? '<span class="convo-filter-sep" aria-hidden="true"></span>' : '';
  return '<div class="convo-host-filters">' + statusGroup + sep + hostGroup + '</div>';
}

window.__renderUnified = function(mode, theme, lang, variant) {
  document.documentElement.setAttribute('data-theme', theme);
  document.documentElement.lang = lang;
  document.documentElement.classList.add('term-mode');
  const isZh = lang === 'zh-CN';
  const rootCls = theme === 'dark' ? 'term-root dark' : 'term-root light';
  const strip = filterStripHtml(isZh, variant);
  if (mode === 'phone') {
    document.body.innerHTML =
      '<div class="' + rootCls + ' stage">' +
        '<header class="term-bar agents-phone-list-bar" style="height:44px;flex:none;display:flex;align-items:center;padding:0 16px;border-bottom:1px solid var(--term-line);font-weight:600;"><span>' + (isZh ? '智能体' : 'Agents') + '</span></header>' +
        '<div class="agents-list agents-phone">' +
          toolbarHtml(isZh) +
          strip +
          sampleRows(isZh) +
        '</div>' +
      '</div>';
  } else if (mode === 'tablet-touch') {
    document.body.innerHTML =
      '<div class="' + rootCls + ' stage" style="position:relative;">' +
        '<div class="convo-picker-back"></div>' +
        '<div class="convo-picker" role="dialog" style="position:absolute;top:40px;left:12px;">' +
          '<div class="convo-picker-title"><span>' + (isZh ? '切换智能体' : 'Switch agent') + '</span></div>' +
          toolbarHtml(isZh) +
          strip +
          sampleRows(isZh) +
        '</div>' +
      '</div>';
  } else if (mode === 'tablet-keyed') {
    document.body.innerHTML =
      '<div class="' + rootCls + ' stage" style="position:relative;">' +
        '<div class="convo-picker-back"></div>' +
        '<div class="convo-picker is-keyed" role="dialog" style="position:absolute;top:44px;left:12px;">' +
          toolbarHtml(isZh) +
          strip +
          sampleRows(isZh) +
        '</div>' +
      '</div>';
  } else {
    document.body.innerHTML =
      '<div class="' + rootCls + ' desk-stage">' +
        '<nav class="convo-side" style="width:288px;">' +
          toolbarHtml(isZh) +
          strip +
          sampleRows(isZh) +
        '</nav>' +
        '<main class="desk-main"></main>' +
      '</div>';
  }

  const toolbar = document.querySelector('.list-toolbar');
  const search = document.querySelector('.list-search');
  const groups = document.querySelector('.convo-list-groups');
  const stripEl = document.querySelector('.convo-host-filters');
  const chips = [...document.querySelectorAll('.convo-host-chip')];
  const sep = document.querySelector('.convo-filter-sep');

  const tbRect = rect(toolbar);
  const searchRect = rect(search);
  const groupsRect = rect(groups);

  if (window.__detachFilterStrip) {
    window.__detachFilterStrip();
    window.__detachFilterStrip = null;
  }

  if (!stripEl) {
    return {
      hasStrip: false,
      docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
      toolbarToGroupsGap: Math.round(groupsRect.top - tbRect.bottom),
    };
  }

  const { attachFilterStrip, syncFilterStripFade } = window.__filterStrip;
  function maskOf(el) {
    const cs = getComputedStyle(el);
    return cs.maskImage || cs.webkitMaskImage || 'none';
  }
  window.__detachFilterStrip = attachFilterStrip(stripEl, { listenFocus: true });

  const initialFade = {
    fadeL: stripEl.classList.contains('fade-l'),
    fadeR: stripEl.classList.contains('fade-r'),
    mask: maskOf(stripEl),
  };

  let midFade = null;
  let endFade = null;
  let focusScrolledIntoView = null;
  const maxScroll = Math.max(0, stripEl.scrollWidth - stripEl.clientWidth);
  if (maxScroll > 4) {
    stripEl.scrollLeft = Math.round(maxScroll / 2);
    syncFilterStripFade(stripEl);
    midFade = {
      fadeL: stripEl.classList.contains('fade-l'),
      fadeR: stripEl.classList.contains('fade-r'),
      mask: maskOf(stripEl),
    };
    stripEl.scrollLeft = maxScroll;
    syncFilterStripFade(stripEl);
    endFade = {
      fadeL: stripEl.classList.contains('fade-l'),
      fadeR: stripEl.classList.contains('fade-r'),
      mask: maskOf(stripEl),
    };
    // Reset to start and verify focusing the rightmost chip scrolls it into view via product attachFilterStrip.
    stripEl.scrollLeft = 0;
    syncFilterStripFade(stripEl);
    const lastChip = chips[chips.length - 1];
    lastChip.focus();
    const lr = lastChip.getBoundingClientRect();
    const sr = stripEl.getBoundingClientRect();
    focusScrolledIntoView = lr.right <= sr.right + 1 && lr.left >= sr.left - 1 && stripEl.scrollLeft > 0;
    window.__focusDiag = {
      hasFocus: document.hasFocus(),
      lr: [lr.left, lr.right],
      sr: [sr.left, sr.right],
      scrollLeft: stripEl.scrollLeft,
      maxScroll,
      active: document.activeElement === lastChip,
      tag: lastChip.tagName,
      text: lastChip.textContent,
    };
    lastChip.blur();
    stripEl.scrollLeft = 0;
    syncFilterStripFade(stripEl);
  }

  window.__setFilterScroll = function(pos) {
    const el = document.querySelector('.convo-host-filters');
    if (!el) return null;
    const max = Math.max(0, el.scrollWidth - el.clientWidth);
    el.scrollLeft = pos === 'end' ? max : pos === 'mid' ? Math.round(max / 2) : Number(pos) || 0;
    syncFilterStripFade(el);
    return {
      scrollLeft: el.scrollLeft,
      fadeL: el.classList.contains('fade-l'),
      fadeR: el.classList.contains('fade-r'),
      mask: maskOf(el),
    };
  };

  const stripRect = rect(stripEl);
  const chipRects = chips.map((c) => rect(c));
  const hitRects = chips.map((c) => chipHitRect(c, stripEl));

  let hitOverlap = false;
  for (let i = 0; i < hitRects.length - 1; i++) {
    if (hitRects[i].right > hitRects[i + 1].left + 0.5) hitOverlap = true;
  }

  const longNameEl = document.querySelector('#host-chip-long .convo-host-chip-name');
  const primaryStatus = document.getElementById('status-chip-primary');
  let tabularStable = null;
  let tabularFontVar = null;
  if (primaryStatus) {
    tabularFontVar = getComputedStyle(primaryStatus).fontVariantNumeric;
    const orig = primaryStatus.textContent;
    primaryStatus.textContent = orig.replace(/\\d+/, '1');
    const w1 = primaryStatus.getBoundingClientRect().width;
    primaryStatus.textContent = orig.replace(/\\d+/, '8');
    const w8 = primaryStatus.getBoundingClientRect().width;
    primaryStatus.textContent = orig;
    tabularStable = Math.abs(w8 - w1) <= 0.5;
  }

  const activeChip = document.querySelector('.convo-host-chip.is-on');
  const inactiveChip = document.querySelector('.convo-host-chip:not(.is-on)');

  return {
    hasStrip: true,
    docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    toolbarOverflowX: toolbar.scrollWidth > toolbar.clientWidth + 1,
    chipCount: chips.length,
    searchLeft: Number(searchRect.left.toFixed(1)),
    firstChipLeft: Number(chipRects[0].left.toFixed(1)),
    leftDelta: Number((chipRects[0].left - searchRect.left).toFixed(1)),
    chipTopSpread: Number((Math.max(...chipRects.map((r) => r.top)) - Math.min(...chipRects.map((r) => r.top))).toFixed(1)),
    chipHeights: chipRects.map((r) => Math.round(r.height)),
    chipMaxLines: Math.max(...chips.map((c) => linesOf(c.querySelector('.convo-host-chip-name') || c))),
    chipRadii: chips.map((c) => parseFloat(getComputedStyle(c).borderTopLeftRadius)),
    hasSep: !!sep,
    sepWidth: sep ? Math.round(rect(sep).width) : 0,
    sepHeight: sep ? Math.round(rect(sep).height) : 0,
    stripScrollW: stripEl.scrollWidth,
    stripClientW: stripEl.clientWidth,
    stripHeight: Math.round(stripRect.height),
    initialFade,
    midFade,
    endFade,
    focusScrolledIntoView,
    focusDiag: window.__focusDiag,
    overlapsToolbar: stripRect.top < tbRect.bottom - 0.5,
    overlapsGroups: stripRect.bottom > groupsRect.top + 0.5,
    minHitW: Number(Math.min(...hitRects.map((h) => h.width)).toFixed(1)),
    minHitH: Number(Math.min(...hitRects.map((h) => h.height)).toFixed(1)),
    hitOverlap,
    longTruncated: longNameEl ? longNameEl.scrollWidth > longNameEl.clientWidth : null,
    longLines: longNameEl ? linesOf(longNameEl) : null,
    tabularFontVar,
    tabularStable,
    activeContrast: activeChip ? Number(elementContrast(activeChip).toFixed(2)) : null,
    inactiveContrast: inactiveChip ? Number(elementContrast(inactiveChip).toFixed(2)) : null,
    activeDistinctBg: activeChip && inactiveChip ? getComputedStyle(activeChip).backgroundColor !== getComputedStyle(inactiveChip).backgroundColor : null,
    activeDistinctColor: activeChip && inactiveChip ? getComputedStyle(activeChip).color !== getComputedStyle(inactiveChip).color : null,
  };
};
</script>
</head>
<body></body>
</html>`

  const server = http.createServer((req, res) => {
    if (req.url === '/filterStrip.js') {
      res.writeHead(200, { 'Content-Type': 'application/javascript; charset=utf-8' })
      res.end(filterStripJs)
      return
    }
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
    res.end(html)
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const port = server.address().port

  const cacheBase = join(webDir, 'node_modules', '.cache', 'phone-filter-chips')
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
    const setVp = async (width, height, touch) => {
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
              { name: 'prefers-reduced-motion', value: 'reduce' },
            ]
          : [
              { name: 'pointer', value: 'fine' },
              { name: 'any-pointer', value: 'fine' },
              { name: 'hover', value: 'hover' },
              { name: 'prefers-reduced-motion', value: 'reduce' },
            ],
      })
      await waitViewportReady(evalJson, width, height, { mobile: touch })
    }

    await cdp('Page.enable')
    // bringToFront returns before a busy browser has given the page focus.
    await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })
    // Full Chromium --headless starts pages unfocused (document.hasFocus() === false),
    // which suppresses focusin dispatch and scroll-on-focus; activate the target first.
    await cdp('Page.bringToFront')
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    for (let i = 0; i < 40; i++) {
      const ready = await evalJson(`Boolean(window.__filterStrip) && document.hasFocus()`)
      if (ready) break
      await new Promise((r) => setTimeout(r, 50))
    }
    assert.equal(await evalJson(`Boolean(window.__filterStrip)`), true, 'product filterStrip module loaded')
    assert.equal(await evalJson(`document.hasFocus()`), true, 'page target must have focus before keyboard focus checks')

    const verifyKeyboardTabReveal = async (ctx) => {
      await evalJson(`(() => {
        const s = document.querySelector('.convo-host-filters');
        const chips = [...s.querySelectorAll('.convo-host-chip')];
        // Emulate roving tabindex with the last occluded chip as the tabbable target.
        for (const c of chips) c.tabIndex = -1;
        chips[0].tabIndex = 0;
        chips[chips.length - 1].tabIndex = 0;
        s.scrollLeft = 0;
        window.__filterStrip.syncFilterStripFade(s);
        chips[0].focus();
      })()`)
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9, nativeVirtualKeyCode: 9 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9, nativeVirtualKeyCode: 9 })
      const tabRes = await evalJson(`(() => {
        const s = document.querySelector('.convo-host-filters');
        const chips = [...s.querySelectorAll('.convo-host-chip')];
        const last = chips[chips.length - 1];
        const lr = last.getBoundingClientRect();
        const sr = s.getBoundingClientRect();
        return {
          active: document.activeElement === last,
          scrollLeft: s.scrollLeft,
          fadeL: s.classList.contains('fade-l'),
          fadeR: s.classList.contains('fade-r'),
          visible: lr.right <= sr.right + 1 && lr.left >= sr.left - 1,
          lr: [lr.left, lr.right],
          sr: [sr.left, sr.right],
        };
      })()`)
      assert.equal(tabRes.active, true, `[${ctx}] Tab must focus occluded chip (${JSON.stringify(tabRes)})`)
      assert.equal(tabRes.visible && tabRes.scrollLeft > 0, true, `[${ctx}] Tab onto occluded chip must scroll it into view (${JSON.stringify(tabRes)})`)
      assert.equal(tabRes.fadeL, true, `[${ctx}] Tab reveal to end keeps left fade (${JSON.stringify(tabRes)})`)
      assert.equal(tabRes.fadeR, false, `[${ctx}] Tab reveal to end clears right fade (${JSON.stringify(tabRes)})`)
      await evalJson(`(() => {
        const s = document.querySelector('.convo-host-filters');
        if (document.activeElement && document.activeElement.blur) document.activeElement.blur();
        s.scrollLeft = 0;
        window.__filterStrip.syncFilterStripFade(s);
      })()`)
    }

    const themes = ['light', 'dark']
    const langs = ['zh-CN', 'en']

    // --- Phone 390 (touch) ---
    await setVp(390, 844, true)
    for (const theme of themes) {
      for (const lang of langs) {
        for (const variant of ['both-unseen-only', 'both', 'status-only', 'host-only', 'none']) {
          const ctx = `390/${theme}/${lang}/${variant}`
          const m = await evalJson(
            `window.__renderUnified('phone', ${JSON.stringify(theme)}, ${JSON.stringify(lang)}, ${JSON.stringify(variant)})`,
          )
          assert.equal(m.docOverflowX, false, `[${ctx}] document must not overflow horizontally`)
          if (variant === 'none') {
            assert.equal(m.hasStrip, false, `[${ctx}] empty filter strip must not render`)
            assert.ok(m.toolbarToGroupsGap <= 12, `[${ctx}] no empty row gap (got ${m.toolbarToGroupsGap}px)`)
            continue
          }
          assert.equal(m.hasStrip, true, `[${ctx}] expected filter strip`)
          assert.equal(m.toolbarOverflowX, false, `[${ctx}] phone toolbar must not overflow`)
          assert.ok(Math.abs(m.leftDelta) <= 1, `[${ctx}] first chip must align with search box (delta=${m.leftDelta}px)`)
          assert.ok(m.chipTopSpread <= 1, `[${ctx}] all chips must sit on a single row (topSpread=${m.chipTopSpread}px)`)
          for (const h of m.chipHeights) {
            assert.ok(h >= 27 && h <= 29, `[${ctx}] visual chip height must be ~28px (got ${h}px)`)
          }
          for (const rad of m.chipRadii) {
            assert.ok(rad >= 14, `[${ctx}] all chips must use pill radius (got ${rad}px)`)
          }
          assert.equal(m.chipMaxLines, 1, `[${ctx}] chips must not wrap text`)
          assert.equal(m.overlapsToolbar, false, `[${ctx}] filter strip must not overlap toolbar`)
          assert.equal(m.overlapsGroups, false, `[${ctx}] filter strip must not overlap list groups`)
          assert.ok(m.minHitW >= 44, `[${ctx}] touch hit width must be >= 44px (got ${m.minHitW}px)`)
          assert.ok(m.minHitH >= 44, `[${ctx}] touch hit height must be >= 44px (got ${m.minHitH}px)`)
          assert.equal(m.hitOverlap, false, `[${ctx}] adjacent chip touch targets must not overlap`)

          const expectSep = variant === 'both' || variant === 'both-unseen-only'
          assert.equal(m.hasSep, expectSep, `[${ctx}] separator presence mismatch`)
          if (expectSep) {
            assert.equal(m.sepWidth, 1, `[${ctx}] separator must be 1px hairline`)
            assert.equal(m.sepHeight, 16, `[${ctx}] separator height must be 16px`)
            assert.ok(m.stripScrollW > m.stripClientW, `[${ctx}] overflow chips must scroll horizontally`)
          }
          if (m.stripScrollW > m.stripClientW + 1) {
            assert.equal(m.initialFade.fadeL, false, `[${ctx}] overflow start must not have left fade`)
            assert.equal(m.initialFade.fadeR, true, `[${ctx}] overflow start must have right fade`)
            assert.ok(m.initialFade.mask.includes('linear-gradient'), `[${ctx}] overflow start must apply mask-image`)
            assert.equal(m.midFade.fadeL, true, `[${ctx}] mid-scroll must have left fade`)
            assert.equal(m.midFade.fadeR, true, `[${ctx}] mid-scroll must have right fade`)
            assert.ok(m.midFade.mask.includes('linear-gradient'), `[${ctx}] mid-scroll must apply both-edge mask-image`)
            assert.equal(m.endFade.fadeL, true, `[${ctx}] right-end scroll must keep left fade`)
            assert.equal(m.endFade.fadeR, false, `[${ctx}] right-end scroll must clear right fade`)
            assert.equal(m.focusScrolledIntoView, true, `[${ctx}] focusing occluded chip must scroll it into view ${JSON.stringify(m.focusDiag)}`)
            await verifyKeyboardTabReveal(ctx)
          } else {
            assert.equal(m.initialFade.fadeL, false, `[${ctx}] non-overflow must not have left fade`)
            assert.equal(m.initialFade.fadeR, false, `[${ctx}] non-overflow must not have right fade`)
            assert.equal(m.initialFade.mask, 'none', `[${ctx}] non-overflow must not apply mask-image`)
          }
          if (variant !== 'status-only') {
            assert.equal(m.longTruncated, true, `[${ctx}] long hostname must truncate with ellipsis`)
            assert.equal(m.longLines, 1, `[${ctx}] long hostname must stay single line`)
          }
          if (variant === 'both' || variant === 'both-unseen-only' || variant === 'status-only') {
            assert.ok(
              m.tabularFontVar && m.tabularFontVar.includes('tabular-nums'),
              `[${ctx}] status chip must use tabular-nums (got ${m.tabularFontVar})`,
            )
            assert.equal(m.tabularStable, true, `[${ctx}] status chip width must not jitter when digit changes`)
          }
          assert.ok(m.activeContrast >= 4.5, `[${ctx}] selected chip contrast >= 4.5 (got ${m.activeContrast})`)
          if (m.inactiveContrast !== null) {
            assert.ok(m.inactiveContrast >= 4.5, `[${ctx}] unselected chip contrast >= 4.5 (got ${m.inactiveContrast})`)
            assert.equal(m.activeDistinctBg, true, `[${ctx}] selected chip bg must differ from unselected`)
            assert.equal(m.activeDistinctColor, true, `[${ctx}] selected chip color must differ from unselected`)
          }

          if (shotsDir && (variant === 'both-unseen-only' || variant === 'both' || variant === 'status-only' || variant === 'none')) {
            await new Promise((r) => setTimeout(r, 30))
            const shot = await cdp('Page.captureScreenshot', {
              format: 'png',
              clip: { x: 0, y: 0, width: 390, height: 320, scale: 2 },
            })
            const suffix = variant === 'both-unseen-only' ? '' : `-${variant}`
            writeFileSync(join(shotsDir, `phone-390-${theme}-${lang}${suffix}.png`), Buffer.from(shot.data, 'base64'))
            if (variant === 'both' && lang === 'zh-CN') {
              await evalJson(`window.__setFilterScroll('mid')`)
              await new Promise((r) => setTimeout(r, 30))
              const shotMid = await cdp('Page.captureScreenshot', {
                format: 'png',
                clip: { x: 0, y: 0, width: 390, height: 320, scale: 2 },
              })
              writeFileSync(join(shotsDir, `phone-390-${theme}-${lang}-both-mid.png`), Buffer.from(shotMid.data, 'base64'))
              await evalJson(`window.__setFilterScroll('end')`)
              await new Promise((r) => setTimeout(r, 30))
              const shotEnd = await cdp('Page.captureScreenshot', {
                format: 'png',
                clip: { x: 0, y: 0, width: 390, height: 320, scale: 2 },
              })
              writeFileSync(join(shotsDir, `phone-390-${theme}-${lang}-both-end.png`), Buffer.from(shotEnd.data, 'base64'))
            }
          }
        }
      }
    }

    // --- Tablet 820 (touch picker + keyed picker) ---
    await setVp(820, 1180, true)
    for (const theme of themes) {
      for (const lang of langs) {
        const ctx = `820-touch/${theme}/${lang}`
        const m = await evalJson(
          `window.__renderUnified('tablet-touch', ${JSON.stringify(theme)}, ${JSON.stringify(lang)}, 'host-only')`,
        )
        assert.equal(m.docOverflowX, false, `[${ctx}] document must not overflow horizontally`)
        assert.ok(Math.abs(m.leftDelta) <= 1, `[${ctx}] tablet touch picker chips must align with search box (delta=${m.leftDelta}px)`)
        assert.ok(m.chipTopSpread <= 1, `[${ctx}] chips on single row`)
        for (const h of m.chipHeights) assert.ok(h >= 27 && h <= 29, `[${ctx}] chip height ~28px (got ${h}px)`)
        assert.equal(m.overlapsToolbar, false, `[${ctx}] no toolbar overlap`)
        assert.equal(m.overlapsGroups, false, `[${ctx}] no groups overlap`)
        assert.ok(m.minHitW >= 44 && m.minHitH >= 44, `[${ctx}] tablet touch hit >= 44x44 (got ${m.minHitW}x${m.minHitH})`)
        assert.equal(m.hitOverlap, false, `[${ctx}] tablet touch hitboxes must not overlap`)
        assert.equal(m.longTruncated, true, `[${ctx}] long hostname truncated`)
        assert.ok(m.activeContrast >= 4.5, `[${ctx}] selected chip contrast >= 4.5 (got ${m.activeContrast})`)
        assert.equal(m.initialFade.fadeL, false, `[${ctx}] tablet touch start no left fade`)
        assert.equal(m.initialFade.fadeR, true, `[${ctx}] tablet touch start has right fade`)
        assert.ok(m.initialFade.mask.includes('linear-gradient'), `[${ctx}] tablet touch has fade mask`)
        assert.equal(m.endFade.fadeR, false, `[${ctx}] tablet touch end clears right fade`)
        assert.equal(m.focusScrolledIntoView, true, `[${ctx}] tablet touch focus scrolls occluded chip into view ${JSON.stringify(m.focusDiag)}`)
        await verifyKeyboardTabReveal(ctx)

        if (shotsDir) {
          await new Promise((r) => setTimeout(r, 30))
          const shot = await cdp('Page.captureScreenshot', {
            format: 'png',
            clip: { x: 0, y: 0, width: 420, height: 360, scale: 2 },
          })
          writeFileSync(join(shotsDir, `tablet-820-${theme}-${lang}.png`), Buffer.from(shot.data, 'base64'))
        }
      }
    }

    await setVp(820, 1180, false)
    for (const theme of themes) {
      for (const lang of langs) {
        const ctx = `820-keyed/${theme}/${lang}`
        const m = await evalJson(
          `window.__renderUnified('tablet-keyed', ${JSON.stringify(theme)}, ${JSON.stringify(lang)}, 'host-only')`,
        )
        assert.equal(m.docOverflowX, false, `[${ctx}] document must not overflow horizontally`)
        assert.ok(Math.abs(m.leftDelta) <= 1, `[${ctx}] keyed picker chips must align with search box (delta=${m.leftDelta}px)`)
        assert.ok(m.chipTopSpread <= 1, `[${ctx}] chips on single row`)
        for (const h of m.chipHeights) assert.ok(h >= 27 && h <= 29, `[${ctx}] chip height ~28px (got ${h}px)`)
        assert.equal(m.longTruncated, true, `[${ctx}] long hostname truncated`)
      }
    }

    // --- Desktop 1440 (fine sidebar) ---
    await setVp(1440, 900, false)
    for (const theme of themes) {
      for (const lang of langs) {
        const ctx = `1440/${theme}/${lang}`
        const m = await evalJson(
          `window.__renderUnified('desktop', ${JSON.stringify(theme)}, ${JSON.stringify(lang)}, 'host-only')`,
        )
        assert.equal(m.docOverflowX, false, `[${ctx}] document must not overflow horizontally`)
        assert.ok(Math.abs(m.leftDelta) <= 1, `[${ctx}] desktop sidebar chips must align with search box (delta=${m.leftDelta}px)`)
        assert.ok(m.chipTopSpread <= 1, `[${ctx}] chips on single row`)
        for (const h of m.chipHeights) assert.ok(h >= 27 && h <= 29, `[${ctx}] chip height ~28px (got ${h}px)`)
        assert.equal(m.overlapsToolbar, false, `[${ctx}] no toolbar overlap`)
        assert.equal(m.overlapsGroups, false, `[${ctx}] no groups overlap`)
        assert.equal(m.longTruncated, true, `[${ctx}] long hostname truncated`)
        assert.ok(m.stripScrollW > m.stripClientW, `[${ctx}] desktop sidebar host chips scroll horizontally`)
        assert.equal(m.initialFade.fadeL, false, `[${ctx}] desktop start no left fade`)
        assert.equal(m.initialFade.fadeR, true, `[${ctx}] desktop start has right fade`)
        assert.ok(m.initialFade.mask.includes('linear-gradient'), `[${ctx}] desktop start has fade mask`)
        assert.equal(m.endFade.fadeL, true, `[${ctx}] desktop end has left fade`)
        assert.equal(m.endFade.fadeR, false, `[${ctx}] desktop end clears right fade`)
        assert.equal(m.focusScrolledIntoView, true, `[${ctx}] desktop focus scrolls occluded chip into view ${JSON.stringify(m.focusDiag)}`)
        await verifyKeyboardTabReveal(ctx)
        assert.ok(m.activeContrast >= 4.5, `[${ctx}] selected chip contrast >= 4.5 (got ${m.activeContrast})`)

        if (shotsDir) {
          await new Promise((r) => setTimeout(r, 30))
          const shot = await cdp('Page.captureScreenshot', {
            format: 'png',
            clip: { x: 0, y: 0, width: 340, height: 340, scale: 1 },
          })
          writeFileSync(join(shotsDir, `desktop-1440-${theme}-${lang}.png`), Buffer.from(shot.data, 'base64'))
        }
      }
    }

    console.log('phone-filter-chips: passed all unit, wiring, and 390/820/1440 x light/dark x zh-CN/en geometry checks')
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
  console.log('phone-filter-chips: unit & wiring passed; browser geometry checks skipped (requires Chromium + Node 22+ WebSocket)')
}
