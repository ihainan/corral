import assert from 'node:assert/strict'
import crypto from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import net from 'node:net'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const flipSrcPath = join(webDir, 'src', 'flip.ts')
const flipTs = readFileSync(flipSrcPath, 'utf8')
const browserOnly = process.argv.includes('--browser-only')

function transpileFlipForNode(source) {
  const js = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  }).outputText
  return js.replace(/import\s+\{[^}]*\}\s+from\s+['"]react['"];?\n?/, 'const useLayoutEffect = () => {}; const useRef = (v) => ({ current: v });\n')
}

function transpileFlipForBrowser(source) {
  const js = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  }).outputText
  return js
    .replace(/import\s+\{[^}]*\}\s+from\s+['"]react['"];?\n?/, 'const { useLayoutEffect, useRef } = window.__fakeReact;\n')
    .replace(/\bexport\s+(?=(?:async\s+)?(?:function|const|let|var|class)\b)/g, '')
    + '\nwindow.__useFlip = useFlip;\n'
}

async function runUnitTests() {
  const code = transpileFlipForNode(flipTs)
  const mod = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`)
  assert.equal(typeof mod.planFlipMoves, 'function', 'flip.ts must export planFlipMoves')
  const { planFlipMoves } = mod

  const sorted = (s) => [...s].sort()

  // 1. Empty / single / no move.
  {
    const r0 = planFlipMoves([], 800)
    assert.deepEqual(sorted(r0.slide), [])
    assert.deepEqual(sorted(r0.fade), [])

    const r1 = planFlipMoves([{ key: 'a', from: 0, to: 0 }], 800)
    assert.deepEqual(sorted(r1.slide), [])
    assert.deepEqual(sorted(r1.fade), [])

    const r2 = planFlipMoves([
      { key: 'a', from: 0, to: 0 },
      { key: 'b', from: 50, to: 51 }, // sub-2px jitter
    ], 800)
    assert.deepEqual(sorted(r2.slide), [])
    assert.deepEqual(sorted(r2.fade), [])
  }

  // 2. Single row moving to the top: that row fades in, all others slide down.
  {
    const r = planFlipMoves([
      { key: 'd', from: 150, to: 0 },
      { key: 'a', from: 0, to: 50 },
      { key: 'b', from: 50, to: 100 },
      { key: 'c', from: 100, to: 150 },
    ], 800)
    assert.deepEqual(sorted(r.slide), ['a', 'b', 'c'], 'others slide down')
    assert.deepEqual(sorted(r.fade), ['d'], 'single row moving to top fades in')
  }

  // 3. Single row moving to the bottom: that row fades in, all others slide up.
  {
    const r = planFlipMoves([
      { key: 'b', from: 50, to: 0 },
      { key: 'c', from: 100, to: 50 },
      { key: 'd', from: 150, to: 100 },
      { key: 'a', from: 0, to: 150 },
    ], 800)
    assert.deepEqual(sorted(r.slide), ['b', 'c', 'd'], 'others slide up')
    assert.deepEqual(sorted(r.fade), ['a'], 'single row moving to bottom fades in')
  }

  // 4. Pure shift (new row inserted at top, no relative reorder): everyone slides.
  {
    const r = planFlipMoves([
      { key: 'a', from: 0, to: 60 },
      { key: 'b', from: 60, to: 120 },
      { key: 'c', from: 120, to: 180 },
    ], 800)
    assert.deepEqual(sorted(r.slide), ['a', 'b', 'c'])
    assert.deepEqual(sorted(r.fade), [])
  }

  // 5. Equal-size group swap with data-flip-fade headings: one group slides,
  // the other group + both headings fade.
  {
    const r = planFlipMoves([
      { key: 'g:2', from: 150, to: 0, fade: true },
      { key: 'r:p2', from: 180, to: 30 },
      { key: 'r:c2', from: 240, to: 90 },
      { key: 'g:1', from: 0, to: 150, fade: true },
      { key: 'r:p1', from: 30, to: 180 },
      { key: 'r:c1', from: 90, to: 240 },
    ], 800)
    assert.equal(r.slide.size, 2, 'one whole group slides')
    assert.ok(
      (r.slide.has('r:p1') && r.slide.has('r:c1')) || (r.slide.has('r:p2') && r.slide.has('r:c2')),
      'the sliding pair keeps its own group together',
    )
    assert.ok(r.fade.has('g:1') && r.fade.has('g:2'), 'both group headings fade')
    assert.equal(r.fade.size, 4, 'other group rows + both headings fade')
  }

  // 6. Asymmetric swap: 1-row group swaps with 3-row group -> 3-row group slides,
  // 1-row group fades (minimum fade set); explicit fade headings must not skew LIS.
  {
    const r = planFlipMoves([
      { key: 'g:small', from: 210, to: 0, fade: true },
      { key: 'r:s1', from: 240, to: 30 },
      { key: 'g:big', from: 0, to: 90, fade: true },
      { key: 'r:b1', from: 30, to: 120 },
      { key: 'r:b2', from: 90, to: 180 },
      { key: 'r:b3', from: 150, to: 240 },
    ], 800)
    assert.deepEqual(sorted(r.slide), ['r:b1', 'r:b2', 'r:b3'])
    assert.deepEqual(sorted(r.fade), ['g:big', 'g:small', 'r:s1'])
  }

  // 7. Stationary middle row must NOT be crossed by sliding rows.
  {
    const r = planFlipMoves([
      { key: 'c', from: 150, to: 0 },
      { key: 'd', from: 200, to: 50 },
      { key: 's', from: 100, to: 100 },
      { key: 'a', from: 0, to: 150 },
      { key: 'b', from: 50, to: 200 },
    ], 800)
    assert.deepEqual(sorted(r.slide), [], 'no row may slide across stationary row s')
    assert.deepEqual(sorted(r.fade), ['a', 'b', 'c', 'd'])
    assert.ok(!r.fade.has('s'), 'stationary row stays untouched')
  }

  // 8. Stationary data-flip-fade heading between groups must NOT be crossed either.
  {
    const r = planFlipMoves([
      { key: 'g:1', from: 0, to: 0, fade: true },
      { key: 'r:3', from: 180, to: 30 },
      { key: 'r:2', from: 90, to: 90 },
      { key: 'g:2', from: 150, to: 150, fade: true },
      { key: 'r:1', from: 30, to: 180 },
      { key: 'r:4', from: 240, to: 240 },
    ], 800)
    assert.deepEqual(sorted(r.slide), [], 'rows swapped across stationary heading g:2 must not slide across it')
    assert.deepEqual(sorted(r.fade), ['r:1', 'r:3'])
  }

  // 9. Far move (> seenHeight): in-order row snaps (neither slides nor fades),
  // while an out-of-order row jumping from far offscreen to top still fades in
  // so the sliding rows below do not overlap it at opacity 1.
  {
    const r = planFlipMoves([
      { key: 'z', from: 1800, to: 0 },
      { key: 'a', from: 0, to: 60 },
      { key: 'b', from: 60, to: 120 },
    ], 600)
    assert.deepEqual(sorted(r.slide), ['a', 'b'])
    assert.deepEqual(sorted(r.fade), ['z'], 'offscreen jump to top fades in instead of snapping over sliding rows')

    const rAllFar = planFlipMoves([
      { key: 'a', from: 0, to: 900 },
      { key: 'b', from: 60, to: 960 },
    ], 600)
    assert.deepEqual(sorted(rAllFar.slide), [], 'in-order shift larger than viewport does not slide')
    assert.deepEqual(sorted(rAllFar.fade), [])
  }

  // 10. Equal `from` (pathological interrupted move): strict `<` prevents both sliding.
  {
    const r = planFlipMoves([
      { key: 'a', from: 100, to: 0 },
      { key: 'b', from: 100, to: 60 },
    ], 800)
    assert.equal(r.slide.size, 1)
    assert.equal(r.fade.size, 1)
  }

  console.log('unit tests: planFlipMoves passed (10 cases)')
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

// Minimal RFC 6455 client for CDP so this test works on Node 20 without
// --experimental-websocket as well as Node 22+.
function connectRawCdpWs(wsUrl) {
  return new Promise((resolveConn, rejectConn) => {
    const u = new URL(wsUrl)
    const key = crypto.randomBytes(16).toString('base64')
    const sock = net.connect(Number(u.port), u.hostname)
    let upgraded = false
    let buf = Buffer.alloc(0)
    let fragChunks = []
    const listeners = { message: [], close: [], error: [] }

    const emit = (ev, arg) => {
      for (const fn of listeners[ev]) fn(arg)
    }

    const sendFrame = (opcode, payloadBuf) => {
      const mask = crypto.randomBytes(4)
      const len = payloadBuf.length
      let head
      if (len < 126) {
        head = Buffer.alloc(2)
        head[0] = 0x80 | opcode
        head[1] = 0x80 | len
      } else if (len < 65536) {
        head = Buffer.alloc(4)
        head[0] = 0x80 | opcode
        head[1] = 0x80 | 126
        head.writeUInt16BE(len, 2)
      } else {
        head = Buffer.alloc(10)
        head[0] = 0x80 | opcode
        head[1] = 0x80 | 127
        head.writeBigUInt64BE(BigInt(len), 2)
      }
      const masked = Buffer.allocUnsafe(len)
      for (let i = 0; i < len; i++) masked[i] = payloadBuf[i] ^ mask[i & 3]
      sock.write(Buffer.concat([head, mask, masked]))
    }

    const client = {
      send(text) {
        sendFrame(0x1, Buffer.from(text, 'utf8'))
      },
      close() {
        try {
          sendFrame(0x8, Buffer.alloc(0))
        } catch {
          // ignore
        }
        sock.end()
      },
      on(ev, fn) {
        listeners[ev].push(fn)
      },
    }

    sock.on('connect', () => {
      const path = `${u.pathname}${u.search}`
      sock.write(
        `GET ${path} HTTP/1.1\r\n` +
        `Host: ${u.host}\r\n` +
        `Upgrade: websocket\r\n` +
        `Connection: Upgrade\r\n` +
        `Sec-WebSocket-Key: ${key}\r\n` +
        `Sec-WebSocket-Version: 13\r\n\r\n`,
      )
    })

    const drainFrames = () => {
      while (buf.length >= 2) {
        const b0 = buf[0]
        const b1 = buf[1]
        const fin = (b0 & 0x80) !== 0
        const op = b0 & 0x0f
        const masked = (b1 & 0x80) !== 0
        let len = b1 & 0x7f
        let off = 2
        if (len === 126) {
          if (buf.length < 4) return
          len = buf.readUInt16BE(2)
          off = 4
        } else if (len === 127) {
          if (buf.length < 10) return
          len = Number(buf.readBigUInt64BE(2))
          off = 10
        }
        const maskLen = masked ? 4 : 0
        if (buf.length < off + maskLen + len) return
        let payload = buf.subarray(off + maskLen, off + maskLen + len)
        if (masked) {
          const m = buf.subarray(off, off + 4)
          payload = Buffer.from(payload)
          for (let i = 0; i < payload.length; i++) payload[i] ^= m[i & 3]
        }
        buf = buf.subarray(off + maskLen + len)
        if (op === 0x8) {
          sock.end()
          return
        }
        if (op === 0x9) {
          sendFrame(0xa, payload)
          continue
        }
        if (op === 0x1 || op === 0x2) {
          fragChunks = [Buffer.from(payload)]
          if (fin) {
            emit('message', Buffer.concat(fragChunks).toString('utf8'))
            fragChunks = []
          }
        } else if (op === 0x0) {
          fragChunks.push(Buffer.from(payload))
          if (fin) {
            emit('message', Buffer.concat(fragChunks).toString('utf8'))
            fragChunks = []
          }
        }
      }
    }

    sock.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!upgraded) {
        const idx = buf.indexOf('\r\n\r\n')
        if (idx === -1) return
        const hdr = buf.subarray(0, idx).toString('utf8')
        if (!/^HTTP\/1\.1 101\b/.test(hdr)) {
          rejectConn(new Error(`WS handshake failed: ${hdr.split('\r\n')[0]}`))
          sock.destroy()
          return
        }
        upgraded = true
        buf = buf.subarray(idx + 4)
        resolveConn(client)
      }
      drainFrames()
    })

    sock.on('error', (err) => {
      if (!upgraded) rejectConn(err)
      else emit('error', err)
    })
    sock.on('close', () => emit('close'))
  })
}

async function runBrowserChecks(bin) {
  const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
  const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
  const flipBrowserJs = transpileFlipForBrowser(flipTs)

  const html = `<!doctype html>
<html data-theme="light" lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}</style>
<style>
  html, body { margin: 0; padding: 0; height: 100%; background: var(--bg); color: var(--fg); }
  #stage { width: 100%; min-height: 100vh; display: flex; }
  .test-sidebar { width: 100%; max-width: 390px; height: 100vh; overflow-y: auto; background: var(--surface); border-right: 1px solid var(--border); }
  .test-hosts-wrap { width: 100%; max-width: 820px; height: 100vh; overflow-y: auto; }
</style>
<script>
// Minimal faithful React hooks driver for useFlip (useRef + useLayoutEffect).
window.__fakeReact = (() => {
  let active = null;
  return {
    createRunner(fn) {
      const inst = { refs: [], idx: 0, effects: [] };
      return function render(...args) {
        inst.idx = 0;
        inst.effects = [];
        active = inst;
        try {
          fn(...args);
        } finally {
          active = null;
        }
        for (const eff of inst.effects) eff();
      };
    },
    useRef(init) {
      const i = active.idx++;
      if (!(i in active.refs)) active.refs[i] = { current: init };
      return active.refs[i];
    },
    useLayoutEffect(fn) {
      active.effects.push(fn);
    },
  };
})();
</script>
<script>${flipBrowserJs}</script>
<script>
function effectiveOpacity(el, stopAt) {
  let op = 1;
  let cur = el;
  while (cur && cur !== stopAt && cur.nodeType === 1) {
    const v = parseFloat(getComputedStyle(cur).opacity);
    if (!Number.isNaN(v)) op *= v;
    cur = cur.parentElement;
  }
  return op;
}

function textRectsOf(el) {
  const rects = [];
  const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
  let node;
  while ((node = walker.nextNode())) {
    if (!node.nodeValue || !node.nodeValue.trim()) continue;
    const range = document.createRange();
    range.selectNodeContents(node);
    for (const r of range.getClientRects()) {
      if (r.width > 0.5 && r.height > 0.5) {
        rects.push({ left: r.left, right: r.right, top: r.top, bottom: r.bottom });
      }
    }
  }
  return rects;
}

function rectsOverlap(a, b) {
  const ox = Math.min(a.right, b.right) - Math.max(a.left, b.left);
  const oy = Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top);
  return ox > 0.5 && oy > 0.5;
}

function sampleFrame(root) {
  const els = [...root.querySelectorAll('[data-flip]')];
  const entries = els.map((el) => {
    const cs = getComputedStyle(el);
    return {
      key: el.dataset.flip,
      opacity: effectiveOpacity(el, root),
      transform: cs.transform,
      rects: textRectsOf(el),
    };
  });
  const overlaps = [];
  for (let i = 0; i < entries.length; i++) {
    if (entries[i].opacity <= 0.5) continue;
    for (let j = i + 1; j < entries.length; j++) {
      if (entries[j].opacity <= 0.5) continue;
      let hit = false;
      for (const ra of entries[i].rects) {
        for (const rb of entries[j].rects) {
          if (rectsOverlap(ra, rb)) {
            hit = true;
            break;
          }
        }
        if (hit) break;
      }
      if (hit) {
        overlaps.push({
          a: entries[i].key,
          b: entries[j].key,
          opA: Number(entries[i].opacity.toFixed(3)),
          opB: Number(entries[j].opacity.toFixed(3)),
          trA: entries[i].transform,
          trB: entries[j].transform,
        });
      }
    }
  }
  return { entries, overlaps };
}

function buildAgentGroupsDom(root, groups) {
  root.innerHTML = '';
  for (const g of groups) {
    const gEl = document.createElement('div');
    gEl.className = 'convo-list-group is-tree';
    gEl.dataset.group = g.id;

    const head = document.createElement('button');
    head.type = 'button';
    head.className = 'convo-list-head is-tree';
    head.dataset.flip = 'g:' + g.id;
    head.dataset.flipFade = '';
    head.innerHTML = '<span class="convo-list-gname mux-name">' + g.label + '</span><span class="convo-list-gcount">' + g.rows.length + '</span>';
    gEl.appendChild(head);

    const tree = document.createElement('div');
    tree.className = 'convo-list-tree';
    for (const r of g.rows) {
      const item = document.createElement('div');
      item.className = 'convo-list-item is-nested' + (r.children && r.children.length ? ' has-children' : '');
      item.dataset.flip = 'r:' + r.key;
      item.innerHTML =
        '<button type="button" class="convo-list-row">' +
          '<span class="convo-list-text">' +
            '<span class="convo-list-line">' +
              '<span class="convo-list-title mux-name">' + r.title + '</span>' +
              '<span class="convo-list-when"><span class="convo-list-when-t">' + r.when + '</span></span>' +
            '</span>' +
            '<span class="convo-list-sub"><span class="convo-list-now">' + r.sub + '</span></span>' +
          '</span>' +
        '</button>';
      tree.appendChild(item);

      if (r.children && r.children.length) {
        const kidsWrap = document.createElement('div');
        kidsWrap.className = 'convo-list-children';
        for (const c of r.children) {
          const cEl = document.createElement('div');
          cEl.className = 'convo-list-item is-nested is-child';
          cEl.dataset.flip = c.task ? ('c:' + r.key + ':' + c.key) : ('r:' + c.key);
          cEl.innerHTML =
            '<button type="button" class="convo-list-row">' +
              '<span class="convo-list-text">' +
                '<span class="convo-list-line">' +
                  '<span class="convo-list-title mux-name">' + c.title + '</span>' +
                  '<span class="convo-list-when"><span class="convo-list-when-t">' + c.when + '</span></span>' +
                '</span>' +
                '<span class="convo-list-sub"><span class="convo-list-now">' + c.sub + '</span></span>' +
              '</span>' +
            '</button>';
          kidsWrap.appendChild(cEl);
        }
        tree.appendChild(kidsWrap);
      }
    }
    gEl.appendChild(tree);
    root.appendChild(gEl);
  }
}

function buildHostsDom(root, sessions) {
  root.innerHTML = '';
  const liveSec = document.createElement('section');
  liveSec.className = 'hosts-section';

  const liveHead = document.createElement('div');
  liveHead.className = 'hosts-sec-head';
  liveHead.dataset.flip = 'live';
  liveHead.dataset.flipIn = '';
  liveHead.innerHTML = '<h2>运行中 <span class="hosts-sec-count">' + sessions.length + '</span></h2>';
  liveSec.appendChild(liveHead);

  const ul = document.createElement('ul');
  ul.className = 'hosts-group';
  for (const s of sessions) {
    const li = document.createElement('li');
    li.className = 'hosts-item hosts-swipe-item';
    li.dataset.flip = 'l:' + s.id;
    li.dataset.flipIn = '';
    li.innerHTML =
      '<div class="hosts-row-shell hosts-swipe-front">' +
        '<span class="hosts-row-body">' +
          '<span class="hosts-row-title">' + s.title + '</span>' +
          '<span class="hosts-row-sub">' + s.sub + '</span>' +
        '</span>' +
      '</div>';
    ul.appendChild(li);
  }
  liveSec.appendChild(ul);
  root.appendChild(liveSec);

  const shared = document.createElement('section');
  shared.className = 'hosts-section';
  shared.dataset.flip = 'shared';
  shared.innerHTML = '<div class="hosts-sec-head"><h2>与你共享</h2></div><ul class="hosts-group"><li class="hosts-item"><div class="hosts-row-shell"><span class="hosts-row-body"><span class="hosts-row-title">shared-gpu-cluster-01</span><span class="hosts-row-sub">alice · 3m</span></span></div></li></ul>';
  root.appendChild(shared);

  const hosts = document.createElement('section');
  hosts.className = 'hosts-section';
  hosts.dataset.flip = 'hosts';
  hosts.innerHTML = '<div class="hosts-sec-head"><h2>主机</h2></div><ul class="hosts-group"><li class="hosts-item"><div class="hosts-row-shell"><span class="hosts-row-body"><span class="hosts-row-title">dev-workstation-alpha</span><span class="hosts-row-sub">online · 2 sessions</span></span></div></li></ul>';
  root.appendChild(hosts);
}

// Reorder DOM nodes IN PLACE (preserving element identities, just like React
// keyed reconciliation does!) so Web Animations and drawnOff behave identically.
function patchOrder(root, renderFn, quiet) {
  renderFn();
  window.__currentFlipRun(quiet);
}

function watchFrames(root, durationMs, midAction) {
  return new Promise((resolveWatch) => {
    const start = performance.now();
    let frameCount = 0;
    let midDone = false;
    const allOverlaps = [];
    const slidKeys = new Set();
    const minOpacity = {};

    function step() {
      const elapsed = performance.now() - start;
      if (midAction && !midDone && elapsed >= midAction.atMs) {
        midDone = true;
        midAction.fn();
      }
      const s = sampleFrame(root);
      frameCount++;
      for (const e of s.entries) {
        if (e.transform && e.transform !== 'none') slidKeys.add(e.key);
        if (minOpacity[e.key] === undefined || e.opacity < minOpacity[e.key]) {
          minOpacity[e.key] = Number(e.opacity.toFixed(3));
        }
      }
      if (s.overlaps.length > 0) {
        allOverlaps.push({ elapsed: Number(elapsed.toFixed(1)), overlaps: s.overlaps });
      }
      if (elapsed < durationMs) {
        requestAnimationFrame(step);
      } else {
        const rest = sampleFrame(root);
        resolveWatch({
          frameCount,
          overlapFrames: allOverlaps.length,
          firstOverlap: allOverlaps[0] || null,
          slidKeys: [...slidKeys].sort(),
          minOpacity,
          restOverlaps: rest.overlaps.length,
          restAllOpaque: rest.entries.every((e) => e.opacity > 0.99 && e.transform === 'none'),
        });
      }
    }
    requestAnimationFrame(step);
  });
}

// Keep one settled FLIP container per kind so we only pay SETTLE_MS once,
// using a quiet change between scenarios (just like switching filters).
const __settled = { agent: null, hosts: null, seq: 0 };

async function getSettledRunner(kind, width) {
  let slot = __settled[kind];
  if (!slot) {
    const stage = document.getElementById('stage') || (() => {
      const s = document.createElement('div');
      s.id = 'stage';
      s.className = 'term-root light';
      document.body.appendChild(s);
      return s;
    })();
    let wrap, root;
    if (kind === 'hosts') {
      wrap = document.createElement('main');
      wrap.className = 'hosts-page test-hosts-wrap';
      stage.appendChild(wrap);
      root = wrap;
    } else {
      wrap = document.createElement('aside');
      wrap.className = 'test-sidebar';
      const list = document.createElement('div');
      list.className = 'convo-list';
      const groupsEl = document.createElement('div');
      groupsEl.className = 'convo-list-groups';
      list.appendChild(groupsEl);
      wrap.appendChild(list);
      stage.appendChild(wrap);
      root = groupsEl;
    }
    const boxRef = { current: root };
    const runFlip = window.__fakeReact.createRunner((quiet) => {
      window.__useFlip(boxRef, quiet);
    });
    runFlip('init');
    await new Promise((r) => setTimeout(r, 1060));
    slot = { wrap, root, runFlip };
    __settled[kind] = slot;
  }
  for (const k of ['agent', 'hosts']) {
    if (__settled[k]) __settled[k].wrap.style.display = k === kind ? '' : 'none';
  }
  if (kind === 'agent') {
    slot.wrap.style.maxWidth = width <= 500 ? '100%' : '340px';
  }
  return slot;
}

window.__runFlipScenario = async function(scenario, width) {
  if (scenario === 'settle-first-second') {
    const tmp = document.createElement('div');
    tmp.className = 'convo-list-groups';
    document.body.appendChild(tmp);
    const boxRef = { current: tmp };
    const runFlip = window.__fakeReact.createRunner((quiet) => window.__useFlip(boxRef, quiet));
    buildAgentGroupsDom(tmp, [
      { id: 'alpha', label: 'Project Alpha Workspace', rows: [
        { key: 'a1', title: 'investigate-auth-refresh-token-race', when: '1m', sub: 'Running tests in auth package' },
        { key: 'a2', title: 'refactor-billing-webhook-handler', when: '2m', sub: 'Editing webhook_handler.go' },
      ] },
    ]);
    runFlip('q0');
    const tree = tmp.querySelector('.convo-list-tree');
    tree.appendChild(tree.firstElementChild);
    runFlip('q0');
    const animCount = [...tmp.querySelectorAll('[data-flip]')].reduce((n, el) => n + el.getAnimations().length, 0);
    tmp.remove();
    return { animCount };
  }

  const kind = scenario === 'hosts-reorder' || scenario === 'hosts-insert-top' ? 'hosts' : 'agent';
  const { root, runFlip } = await getSettledRunner(kind, width);
  const q = 'sc-' + (++__settled.seq);

  if (scenario === 'group-and-children-swap') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-alpha',
        label: 'corral-gateway-production',
        rows: [
          {
            key: 'alpha-parent',
            title: 'fix-corrald-pane-check-retry-under-load',
            when: '刚刚',
            sub: '等你输入下一步指示',
            children: [
              { key: 'alpha-child-1', title: 'subagent-verify-proc-stat-parsing', when: '1m', sub: '正在读取 /proc 状态文件' },
              { key: 'alpha-child-2', title: 'subagent-review-gateway-error-mapping', when: '2m', sub: '等待审批：运行 go test' },
            ],
          },
        ],
      },
      {
        id: 'proj-beta',
        label: 'frontend-workbench-layout',
        rows: [
          {
            key: 'beta-parent',
            title: 'prevent-overlapping-rows-during-list-reorder',
            when: '3m',
            sub: '正在检查移动端 390px 列表重排动画',
            children: [
              { key: 'beta-child-1', title: 'subagent-measure-frame-text-boxes', when: '4m', sub: '采样每一帧文本矩形' },
              { key: 'beta-task-1', task: true, title: 'pnpm --dir web run test', when: '4m', sub: '运行前端布局测试' },
            ],
          },
        ],
      },
    ]);
    runFlip(q);

    // Swap group B above group A in place (keeping existing DOM nodes!).
    const gA = root.querySelector('[data-group="proj-alpha"]');
    const gB = root.querySelector('[data-group="proj-beta"]');
    root.insertBefore(gB, gA);
    runFlip(q);
    return await watchFrames(root, 290);
  }

  if (scenario === 'parent-children-swap') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-main',
        label: 'corral-monorepo',
        rows: [
          {
            key: 'p1',
            title: 'parent-one-database-migration-planner',
            when: '1m',
            sub: '等待确认表结构变更方案',
            children: [
              { key: 'p1c1', title: 'child-one-check-postgres-indexes', when: '1m', sub: '正在分析查询执行计划' },
              { key: 'p1c2', title: 'child-two-write-rollback-script', when: '2m', sub: '已完成回滚脚本草稿' },
            ],
          },
          {
            key: 'p2',
            title: 'parent-two-oauth-session-hardening',
            when: '3m',
            sub: '正在运行安全回归测试套件',
            children: [
              { key: 'p2c1', title: 'child-three-audit-cookie-flags', when: '3m', sub: '检查 SameSite 与 HttpOnly' },
              { key: 'p2c2', title: 'child-four-verify-csrf-headers', when: '4m', sub: '校验跨站请求头' },
            ],
          },
        ],
      },
    ]);
    runFlip(q);

    // Move parent 2 + its children container before parent 1.
    const tree = root.querySelector('.convo-list-tree');
    const [p1El, p1Kids, p2El, p2Kids] = [...tree.children];
    tree.insertBefore(p2El, p1El);
    tree.insertBefore(p2Kids, p1El);
    runFlip(q);
    return await watchFrames(root, 290);
  }

  if (scenario === 'single-to-top') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-flat',
        label: 'active-agents',
        rows: [
          { key: 'r1', title: 'agent-row-one-long-workspace-title', when: '1m', sub: '正在编译服务端代码' },
          { key: 'r2', title: 'agent-row-two-long-workspace-title', when: '2m', sub: '正在运行集成测试' },
          { key: 'r3', title: 'agent-row-three-long-workspace-title', when: '3m', sub: '等待审批执行命令' },
          { key: 'r4', title: 'agent-row-four-jumped-to-top-now', when: '刚刚', sub: '需要立即处理的提问' },
        ],
      },
    ]);
    runFlip(q);

    // Move r4 to top.
    const tree = root.querySelector('.convo-list-tree');
    const r4 = root.querySelector('[data-flip="r:r4"]');
    tree.insertBefore(r4, tree.firstElementChild);
    runFlip(q);
    return await watchFrames(root, 290);
  }

  if (scenario === 'hosts-reorder') {
    buildHostsDom(root, [
      { id: 's1', title: 'prod-gpu-node-01 · claude-main', sub: '1 个智能体运行中 · 2m' },
      { id: 's2', title: 'staging-builder-02 · codex-ci', sub: '空闲 · 5m' },
      { id: 's3', title: 'dev-macbook-pro · approval-waiting', sub: '1 个智能体在等你 · 刚刚' },
    ]);
    runFlip(q);

    // Move s3 to the top of running sessions.
    const ul = root.querySelector('.hosts-group');
    const s3 = root.querySelector('[data-flip="l:s3"]');
    ul.insertBefore(s3, ul.firstElementChild);
    runFlip(q);
    return await watchFrames(root, 290);
  }

  if (scenario === 'hosts-insert-top') {
    buildHostsDom(root, [
      { id: 's1', title: 'prod-gpu-node-01 · claude-main', sub: '1 个智能体运行中 · 2m' },
      { id: 's2', title: 'staging-builder-02 · codex-ci', sub: '空闲 · 5m' },
    ]);
    runFlip(q);

    // Insert a brand-new running session at top (data-flip-in) while s1, s2, shared, hosts slide down.
    const ul = root.querySelector('.hosts-group');
    const li = document.createElement('li');
    li.className = 'hosts-item hosts-swipe-item';
    li.dataset.flip = 'l:s-new';
    li.dataset.flipIn = '';
    li.innerHTML =
      '<div class="hosts-row-shell hosts-swipe-front">' +
        '<span class="hosts-row-body">' +
          '<span class="hosts-row-title">fresh-session-just-started</span>' +
          '<span class="hosts-row-sub">刚刚</span>' +
        '</span>' +
      '</div>';
    ul.insertBefore(li, ul.firstElementChild);
    runFlip(q);
    return await watchFrames(root, 290);
  }

  if (scenario === 'interrupted-swap') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-int',
        label: 'interrupted-list',
        rows: [
          { key: 'i1', title: 'interrupted-row-alpha-first-item', when: '1m', sub: 'First item subtitle line' },
          { key: 'i2', title: 'interrupted-row-beta-second-item', when: '2m', sub: 'Second item subtitle line' },
          { key: 'i3', title: 'interrupted-row-gamma-third-item', when: '3m', sub: 'Third item subtitle line' },
          { key: 'i4', title: 'interrupted-row-delta-fourth-item', when: '4m', sub: 'Fourth item subtitle line' },
        ],
      },
    ]);
    runFlip(q);

    const tree = root.querySelector('.convo-list-tree');
    const i4 = root.querySelector('[data-flip="r:i4"]');
    tree.insertBefore(i4, tree.firstElementChild);
    runFlip(q);

    // Interrupt mid-flight at ~45ms by moving i3 above i4 (so fading i4 shifts
    // while still invisible, and i1/i2 reverse/shift mid-slide).
    const i3 = root.querySelector('[data-flip="r:i3"]');
    return await watchFrames(root, 340, {
      atMs: 45,
      fn: () => {
        tree.insertBefore(i3, tree.firstElementChild);
        runFlip(q);
      },
    });
  }

  if (scenario === 'quiet-and-hidden') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-q',
        label: 'quiet-check',
        rows: [
          { key: 'q1', title: 'quiet-row-one', when: '1m', sub: 'Sub one' },
          { key: 'q2', title: 'quiet-row-two', when: '2m', sub: 'Sub two' },
        ],
      },
    ]);
    runFlip(q);

    const tree = root.querySelector('.convo-list-tree');
    const q2 = root.querySelector('[data-flip="r:q2"]');
    tree.insertBefore(q2, tree.firstElementChild);
    // Change quiet key: must NOT animate.
    runFlip(q + '-changed');
    const quietAnims = [...root.querySelectorAll('[data-flip]')].reduce((n, el) => n + el.getAnimations().length, 0);

    // Simulate document.hidden === true: must NOT animate.
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true });
    let hiddenAnims = -1;
    try {
      const q1 = root.querySelector('[data-flip="r:q1"]');
      tree.insertBefore(q1, tree.firstElementChild);
      runFlip(q + '-changed');
      hiddenAnims = [...root.querySelectorAll('[data-flip]')].reduce((n, el) => n + el.getAnimations().length, 0);
    } finally {
      delete document.hidden;
    }
    return { quietAnims, hiddenAnims };
  }

  throw new Error('unknown scenario: ' + scenario);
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

  const cacheBase = join(webDir, 'node_modules', '.cache', 'flip-reorder')
  mkdirSync(cacheBase, { recursive: true })
  const chromeUserDataDir = mkdtempSync(join(cacheBase, 'chrome-'))

  const proc = spawn(
    bin,
    [
      '--headless=new',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--no-sandbox',
      `--user-data-dir=${chromeUserDataDir}`,
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      'about:blank',
    ],
    { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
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
    ws = await connectRawCdpWs(pageTarget.webSocketDebuggerUrl)

    let nextId = 1
    const pending = new Map()
    ws.on('message', (data) => {
      const msg = JSON.parse(data)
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

    const viewports = [
      { w: 390, h: 844, mobile: true },
      { w: 820, h: 1180, mobile: true },
      { w: 1440, h: 900, mobile: false },
    ]

    for (const vp of viewports) {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width: vp.w,
        height: vp.h,
        deviceScaleFactor: vp.mobile ? 2 : 1,
        mobile: vp.mobile,
      })
      await waitViewportReady(evalJson, vp.w, vp.h, { mobile: vp.mobile })

      // 1. Group + parent/child swap
      const gSwap = await evalJson(`window.__runFlipScenario('group-and-children-swap', ${vp.w})`)
      assert.ok(gSwap.frameCount >= 5, `${vp.w}px group swap must sample multiple frames (got ${gSwap.frameCount})`)
      assert.equal(
        gSwap.overlapFrames,
        0,
        `${vp.w}px group+children swap had overlapping text with both opacity > 0.5: ${JSON.stringify(gSwap.firstOverlap)}`,
      )
      assert.ok(gSwap.slidKeys.length >= 2, `${vp.w}px group swap should slide the kept-order group (slid=${JSON.stringify(gSwap.slidKeys)})`)
      assert.equal(gSwap.restOverlaps, 0, `${vp.w}px group swap must have 0 overlaps at rest`)
      assert.ok(gSwap.restAllOpaque, `${vp.w}px group swap must settle to opacity 1 and transform none`)

      // 2. Parent+child block swap inside same group
      const pSwap = await evalJson(`window.__runFlipScenario('parent-children-swap', ${vp.w})`)
      assert.ok(pSwap.frameCount >= 5, `${vp.w}px parent+children swap must sample multiple frames`)
      assert.equal(
        pSwap.overlapFrames,
        0,
        `${vp.w}px parent+children swap had overlapping text with both opacity > 0.5: ${JSON.stringify(pSwap.firstOverlap)}`,
      )
      assert.ok(pSwap.slidKeys.length >= 3, `${vp.w}px parent+children swap should slide one block of 3 rows (slid=${JSON.stringify(pSwap.slidKeys)})`)
      assert.ok(pSwap.restAllOpaque, `${vp.w}px parent+children swap must settle cleanly`)

      // 3. Single row moving to top: r1/r2/r3 slide down, r4 fades in.
      const sTop = await evalJson(`window.__runFlipScenario('single-to-top', ${vp.w})`)
      assert.equal(
        sTop.overlapFrames,
        0,
        `${vp.w}px single-to-top had overlapping text with both opacity > 0.5: ${JSON.stringify(sTop.firstOverlap)}`,
      )
      assert.ok(
        sTop.slidKeys.includes('r:r1') && sTop.slidKeys.includes('r:r2') && sTop.slidKeys.includes('r:r3'),
        `${vp.w}px single-to-top must slide r1, r2, r3 down (slid=${JSON.stringify(sTop.slidKeys)})`,
      )
      assert.ok(!sTop.slidKeys.includes('r:r4'), `${vp.w}px single-to-top must fade r4 instead of sliding it`)
      assert.ok(sTop.minOpacity['r:r4'] < 0.5, `${vp.w}px single-to-top r4 must fade in from below 0.5 (got ${sTop.minOpacity['r:r4']})`)
      assert.ok(sTop.restAllOpaque, `${vp.w}px single-to-top must settle cleanly`)

      // 4. Hosts.tsx running sessions reorder + new session inserted at top
      const hSwap = await evalJson(`window.__runFlipScenario('hosts-reorder', ${vp.w})`)
      assert.equal(
        hSwap.overlapFrames,
        0,
        `${vp.w}px hosts-reorder had overlapping text with both opacity > 0.5: ${JSON.stringify(hSwap.firstOverlap)}`,
      )
      assert.ok(
        hSwap.slidKeys.includes('l:s1') && hSwap.slidKeys.includes('l:s2'),
        `${vp.w}px hosts-reorder must slide s1, s2 down (slid=${JSON.stringify(hSwap.slidKeys)})`,
      )
      assert.ok(!hSwap.slidKeys.includes('l:s3'), `${vp.w}px hosts-reorder must fade s3 instead of sliding`)
      assert.ok(hSwap.restAllOpaque, `${vp.w}px hosts-reorder must settle cleanly`)

      const hIns = await evalJson(`window.__runFlipScenario('hosts-insert-top', ${vp.w})`)
      assert.equal(
        hIns.overlapFrames,
        0,
        `${vp.w}px hosts-insert-top had overlapping text with both opacity > 0.5: ${JSON.stringify(hIns.firstOverlap)}`,
      )
      assert.ok(hIns.slidKeys.includes('l:s1') && hIns.slidKeys.includes('l:s2'), `${vp.w}px hosts-insert-top must slide existing sessions down`)
      assert.ok(hIns.minOpacity['l:s-new'] < 0.5, `${vp.w}px hosts-insert-top new session must fade in cleanly`)
      assert.ok(hIns.restAllOpaque, `${vp.w}px hosts-insert-top must settle cleanly`)

      console.log(`browser check ${vp.w}px: PASS (groupSwap=${gSwap.frameCount}f, parentSwap=${pSwap.frameCount}f, singleTop=${sTop.frameCount}f, hosts=${hSwap.frameCount}f, hostsInsert=${hIns.frameCount}f)`)
    }

    // 5. Interrupted move, first-second settle, quiet change, hidden page, reduced motion (at 390px).
    await cdp('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true })
    await waitViewportReady(evalJson, 390, 844, { mobile: true })

    const settleRes = await evalJson(`window.__runFlipScenario('settle-first-second', 390)`)
    assert.equal(settleRes.animCount, 0, 'first second must not animate')

    const quietRes = await evalJson(`window.__runFlipScenario('quiet-and-hidden', 390)`)
    assert.equal(quietRes.quietAnims, 0, 'quiet change must not animate')
    assert.equal(quietRes.hiddenAnims, 0, 'hidden page must not animate')

    const intRes = await evalJson(`window.__runFlipScenario('interrupted-swap', 390)`)
    assert.equal(
      intRes.overlapFrames,
      0,
      `interrupted swap had overlapping text with both opacity > 0.5: ${JSON.stringify(intRes.firstOverlap)}`,
    )
    assert.ok(intRes.restAllOpaque, 'interrupted swap must settle cleanly')

    await cdp('Emulation.setEmulatedMedia', {
      features: [{ name: 'prefers-reduced-motion', value: 'reduce' }],
    })
    const redRes = await evalJson(`window.__runFlipScenario('single-to-top', 390)`)
    assert.equal(redRes.slidKeys.length, 0, 'reduced motion must not slide')
    assert.equal(redRes.minOpacity['r:r4'], 1, 'reduced motion must not fade')
    console.log('browser check guards (settle, quiet, hidden, interrupted, reduced-motion): PASS')
  } finally {
    if (ws) ws.close()
    await stopProcessGroup(proc)
    server.close()
    rmSync(chromeUserDataDir, { recursive: true, force: true })
  }
}

if (!browserOnly) {
  await runUnitTests()
}

const bin = findChromium()
if (!bin) {
  if (process.env.CI) {
    throw new Error('Chromium not found in CI for test-flip-reorder.mjs')
  }
  console.log('SKIP browser checks in test-flip-reorder.mjs: no Chromium found')
} else {
  await runBrowserChecks(bin)
}
