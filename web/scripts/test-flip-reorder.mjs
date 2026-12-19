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

// Guard: Round 2 simplified flip.ts without LIS/planFlipMoves.
assert.ok(!flipTs.includes('planFlipMoves'), 'flip.ts must no longer contain planFlipMoves/LIS')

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
  .test-perf-scroller { width: 390px; height: 600px; overflow-y: auto; }
  .test-perf-row { height: 48px; line-height: 48px; padding: 0 12px; }
</style>
<script>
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
    if (entries[i].opacity <= 0.01) continue;
    for (let j = i + 1; j < entries.length; j++) {
      if (entries[j].opacity <= 0.01) continue;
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

function makeAgentRowEl(r) {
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
  return item;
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
      tree.appendChild(makeAgentRowEl(r));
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

const __settled = { agent: null, hosts: null, perf: null, seq: 0 };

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
    } else if (kind === 'perf') {
      wrap = document.createElement('div');
      wrap.className = 'test-perf-scroller';
      root = document.createElement('div');
      wrap.appendChild(root);
      stage.appendChild(wrap);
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
  for (const k of ['agent', 'hosts', 'perf']) {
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

  const kind = (scenario === 'hosts-reorder' || scenario === 'hosts-insert-top') ? 'hosts'
    : (scenario === 'perf-1000-reverse' || scenario === 'perf-1000-block-swap') ? 'perf' : 'agent';
  const { root, runFlip } = await getSettledRunner(kind, width);
  const q = 'sc-' + (++__settled.seq);

  // Pinned flat list (phone/tablet/desktop) with two parent groups that each
  // have sub-agent + background-task child rows + an idle-fold row: reorder the
  // two parent groups and sample every frame.
  if (scenario === 'pinned-flat-reorder-with-children') {
    root.classList.add('is-flat');
    root.innerHTML = '';
    const gEl = document.createElement('div');
    gEl.className = 'convo-list-group';
    gEl.dataset.group = 'convo.group.pinned';

    const head = document.createElement('button');
    head.type = 'button';
    head.className = 'convo-list-head is-section';
    head.dataset.flip = 'g:convo.group.pinned';
    head.dataset.flipFade = '';
    head.innerHTML = '<span class="convo-list-slabel">Pinned</span><span class="convo-list-gcount">2</span>';
    gEl.appendChild(head);

    const makeFlatGroup = (key, title, when, kids, foldText) => {
      const p = makeAgentRowEl({ key, title, when, sub: 'Active workspace' });
      const wrap = document.createElement('div');
      wrap.className = 'convo-list-children';
      for (const c of kids) {
        const cEl = document.createElement('div');
        cEl.className = 'convo-list-item is-nested is-child is-single';
        cEl.dataset.flip = c.task ? ('m:' + key + ':' + c.key) : ('c:' + key + ':' + c.key);
        cEl.innerHTML =
          '<button type="button" class="convo-list-row is-nested is-child">' +
            '<span class="convo-list-text"><span class="convo-list-line">' +
              '<span class="convo-list-title mux-name">' + c.title + '</span>' +
              '<span class="convo-list-when"><span class="convo-list-when-t">' + c.when + '</span></span>' +
            '</span></span>' +
          '</button>';
        wrap.appendChild(cEl);
      }
      if (foldText) {
        const fEl = document.createElement('div');
        fEl.className = 'convo-list-item is-nested is-child is-single is-idle-fold';
        fEl.dataset.flip = 'f:' + key;
        fEl.innerHTML = '<button type="button" class="convo-list-row is-nested is-child is-idle-fold"><span class="convo-idle-fold-label">' + foldText + '</span></button>';
        wrap.appendChild(fEl);
      }
      return [p, wrap];
    };

    const [pA, kidsA] = makeFlatGroup('pin-a', 'Pinned Agent Alpha', '4m', [
      { key: 'a-sub1', title: 'subagent-inspect-layout-metrics', when: '6m' },
      { key: 'a-cmd1', task: true, title: 'go test ./internal/web', when: '5m' },
    ], '2 completed');
    const [pB, kidsB] = makeFlatGroup('pin-b', 'Pinned Agent Beta', 'Just now', [
      { key: 'b-sub1', title: 'subagent-verify-markdown-html', when: '2m' },
      { key: 'b-sub2', title: 'subagent-check-mobile-overflow', when: '1m' },
      { key: 'b-cmd1', task: true, title: 'pnpm --dir web build', when: '1m' },
    ]);
    gEl.append(pA, kidsA, pB, kidsB);
    root.appendChild(gEl);
    runFlip(q);

    // Reorder: move Pinned Agent Beta + its children above Pinned Agent Alpha.
    gEl.insertBefore(pB, pA);
    gEl.insertBefore(kidsB, pA);
    runFlip(q);
    const res = await watchFrames(root, 260);
    root.classList.remove('is-flat');
    return res;
  }

  // Height growth above child rows (order-preserving): parent row grows taller
  // (e.g. gains a blocked prompt line) while children below shift down. Must
  // never slide child text over the parent's newly added second line.
  if (scenario === 'parent-height-growth-above-child') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-grow',
        label: 'height-growth-check',
        rows: [
          {
            key: 'grow-parent',
            title: 'parent-row-that-gains-extra-lines',
            when: '1m',
            sub: 'Idle',
            children: [
              { key: 'grow-child-1', title: 'child-row-directly-below-parent', when: '2m', sub: 'Running background check' },
              { key: 'grow-child-2', title: 'child-row-second-below-parent', when: '3m', sub: 'Waiting for completion' },
            ],
          },
        ],
      },
    ]);
    runFlip(q);
    const parentText = root.querySelector('[data-flip="r:grow-parent"] .convo-list-text');
    const extra = document.createElement('span');
    extra.className = 'convo-list-now is-blocked';
    extra.textContent = 'Needs approval: run integration verification suite on host';
    parentText.appendChild(extra);
    runFlip(q);
    return await watchFrames(root, 260);
  }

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
    const gA = root.querySelector('[data-group="proj-alpha"]');
    const gB = root.querySelector('[data-group="proj-beta"]');
    root.insertBefore(gB, gA);
    runFlip(q);
    return await watchFrames(root, 240);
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
    const tree = root.querySelector('.convo-list-tree');
    const [p1El, p1Kids, p2El, p2Kids] = [...tree.children];
    tree.insertBefore(p2El, p1El);
    tree.insertBefore(p2Kids, p1El);
    runFlip(q);
    return await watchFrames(root, 240);
  }

  // Order-preserving insert of a brand-new unmarked row (Item 15):
  // A, B, C, D keep their relative order and slide down; new row E (no data-flip-in)
  // fades in after the slide clears so it never covers sliding row A.
  if (scenario === 'item15-insert-unmarked-above-sliding') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-flat',
        label: 'active-agents',
        rows: [
          { key: 'r1', title: 'agent-row-one-long-workspace-title', when: '1m', sub: '正在编译服务端代码' },
          { key: 'r2', title: 'agent-row-two-long-workspace-title', when: '2m', sub: '正在运行集成测试' },
          { key: 'r3', title: 'agent-row-three-long-workspace-title', when: '3m', sub: '等待审批执行命令' },
          { key: 'r4', title: 'agent-row-four-long-workspace-title', when: '4m', sub: '等待输入' },
        ],
      },
    ]);
    runFlip(q);
    const tree = root.querySelector('.convo-list-tree');
    const newRow = makeAgentRowEl({ key: 'e-new', title: 'brand-new-agent-without-flip-in-attr', when: '刚刚', sub: '新出现的智能体行' });
    tree.insertBefore(newRow, tree.firstElementChild);
    runFlip(q);
    return await watchFrames(root, 290);
  }

  // Item 15 exact case: ABCD -> EABDC (new unmarked row E + D/C reorder).
  if (scenario === 'item15-insert-and-reorder') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-flat',
        label: 'active-agents',
        rows: [
          { key: 'A', title: 'agent-row-A-workspace', when: '1m', sub: 'Subtitle A' },
          { key: 'B', title: 'agent-row-B-workspace', when: '2m', sub: 'Subtitle B' },
          { key: 'C', title: 'agent-row-C-workspace', when: '3m', sub: 'Subtitle C' },
          { key: 'D', title: 'agent-row-D-workspace', when: '4m', sub: 'Subtitle D' },
        ],
      },
    ]);
    runFlip(q);
    const tree = root.querySelector('.convo-list-tree');
    const newRow = makeAgentRowEl({ key: 'E', title: 'agent-row-E-brand-new', when: '刚刚', sub: 'Subtitle E' });
    const rowC = root.querySelector('[data-flip="r:C"]');
    const rowD = root.querySelector('[data-flip="r:D"]');
    tree.insertBefore(newRow, tree.firstElementChild);
    tree.insertBefore(rowD, rowC);
    runFlip(q);
    return await watchFrames(root, 240);
  }

  if (scenario === 'hosts-reorder') {
    buildHostsDom(root, [
      { id: 's1', title: 'prod-gpu-node-01 · claude-main', sub: '1 个智能体运行中 · 2m' },
      { id: 's2', title: 'staging-builder-02 · codex-ci', sub: '空闲 · 5m' },
      { id: 's3', title: 'dev-macbook-pro · approval-waiting', sub: '1 个智能体在等你 · 刚刚' },
    ]);
    runFlip(q);
    const ul = root.querySelector('.hosts-group');
    const s3 = root.querySelector('[data-flip="l:s3"]');
    ul.insertBefore(s3, ul.firstElementChild);
    runFlip(q);
    return await watchFrames(root, 240);
  }

  if (scenario === 'hosts-insert-top') {
    buildHostsDom(root, [
      { id: 's1', title: 'prod-gpu-node-01 · claude-main', sub: '1 个智能体运行中 · 2m' },
      { id: 's2', title: 'staging-builder-02 · codex-ci', sub: '空闲 · 5m' },
    ]);
    runFlip(q);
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

  // Item 12: toggle CAB <-> ACB 12 times every 100ms; row C must NEVER become
  // invisible (minOpacity >= 0.4) and must reach full opacity during the loop.
  if (scenario === 'item12-repeated-reorders-never-hide') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-12',
        label: 'rapid-reorders',
        rows: [
          { key: 'A', title: 'agent-A-title', when: '1m', sub: 'Sub A' },
          { key: 'B', title: 'agent-B-title', when: '2m', sub: 'Sub B' },
          { key: 'C', title: 'agent-C-title', when: '3m', sub: 'Sub C' },
        ],
      },
    ]);
    runFlip(q);
    const tree = root.querySelector('.convo-list-tree');
    const map = {
      A: root.querySelector('[data-flip="r:A"]'),
      B: root.querySelector('[data-flip="r:B"]'),
      C: root.querySelector('[data-flip="r:C"]'),
    };
    let minOpC = 1;
    let maxOpC = 0;
    for (let step = 0; step < 12; step++) {
      const ord = step % 2 === 0 ? ['C', 'A', 'B'] : ['A', 'C', 'B'];
      for (const k of ord) tree.appendChild(map[k]);
      runFlip(q);
      const tStart = performance.now();
      while (performance.now() - tStart < 100) {
        await new Promise((r) => requestAnimationFrame(r));
        const op = parseFloat(getComputedStyle(map.C).opacity);
        if (op < minOpC) minOpC = op;
        if (op > maxOpC) maxOpC = op;
      }
    }
    return { minOpC: Number(minOpC.toFixed(3)), maxOpC: Number(maxOpC.toFixed(3)) };
  }

  // Item 13a: ABCDEFGH -> EFGHABCD -> (17ms) -> FGHEABCD.
  if (scenario === 'item13-rapid-double-reorder') {
    const keys = ['A', 'B', 'C', 'D', 'E', 'F', 'G', 'H'];
    buildAgentGroupsDom(root, [
      {
        id: 'proj-13',
        label: 'double-reorder',
        rows: keys.map((k) => ({ key: k, title: 'agent-row-' + k + '-title', when: '1m', sub: 'Subtitle for row ' + k })),
      },
    ]);
    runFlip(q);
    const tree = root.querySelector('.convo-list-tree');
    const map = Object.fromEntries(keys.map((k) => [k, root.querySelector('[data-flip="r:' + k + '"]')]));
    for (const k of ['E', 'F', 'G', 'H', 'A', 'B', 'C', 'D']) tree.appendChild(map[k]);
    runFlip(q);
    return await watchFrames(root, 260, {
      atMs: 17,
      fn: () => {
        for (const k of ['F', 'G', 'H', 'E', 'A', 'B', 'C', 'D']) tree.appendChild(map[k]);
        runFlip(q);
      },
    });
  }

  // Item 13b: Order-preserving slide (insert X at top -> A..D slide down)
  // interrupted 17ms later by a reorder (swap C and D) -> slides cancel at once.
  if (scenario === 'item13-slide-interrupted-by-reorder') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-13b',
        label: 'slide-then-reorder',
        rows: ['A', 'B', 'C', 'D'].map((k) => ({ key: k, title: 'agent-row-' + k, when: '1m', sub: 'Subtitle ' + k })),
      },
    ]);
    runFlip(q);
    const tree = root.querySelector('.convo-list-tree');
    const xRow = makeAgentRowEl({ key: 'X', title: 'inserted-row-X', when: '刚刚', sub: 'New row X' });
    tree.insertBefore(xRow, tree.firstElementChild);
    runFlip(q);
    const rowC = root.querySelector('[data-flip="r:C"]');
    const rowD = root.querySelector('[data-flip="r:D"]');
    return await watchFrames(root, 260, {
      atMs: 17,
      fn: () => {
        tree.insertBefore(rowD, rowC);
        runFlip(q);
      },
    });
  }

  // Review2 Item 12: AB -> insert X -> (17ms) -> insert Y must never overlap.
  if (scenario === 'r3-item12-consecutive-inserts') {
    buildAgentGroupsDom(root, [
      {
        id: 'proj-r3-12',
        label: 'consecutive-inserts',
        rows: [
          { key: 'A', title: 'agent-row-A-title', when: '1m', sub: 'Subtitle for row A' },
          { key: 'B', title: 'agent-row-B-title', when: '2m', sub: 'Subtitle for row B' },
        ],
      },
    ]);
    runFlip(q);
    const tree = root.querySelector('.convo-list-tree');
    const xRow = makeAgentRowEl({ key: 'X', title: 'inserted-row-X', when: '刚刚', sub: 'New row X' });
    tree.insertBefore(xRow, tree.firstElementChild);
    runFlip(q);
    return await watchFrames(root, 260, {
      atMs: 17,
      fn: () => {
        const yRow = makeAgentRowEl({ key: 'Y', title: 'inserted-row-Y', when: '刚刚', sub: 'New row Y' });
        tree.insertBefore(yRow, tree.firstElementChild);
        runFlip(q);
      },
    });
  }

  // Review2 Item 13: Expanding/collapsing an area above a data-flip-fade group
  // heading every 100 ms for 1.2 s must NOT keep the heading invisible.
  if (scenario === 'r3-item13-heading-repeated-moves') {
    root.innerHTML = '';
    const spacer = document.createElement('div');
    spacer.style.height = '0px';
    root.appendChild(spacer);
    const sec = document.createElement('section');
    sec.className = 'convo-list-group';
    const head = document.createElement('div');
    head.className = 'convo-list-ghead';
    head.dataset.flip = 'g:r3-13';
    head.dataset.flipFade = '';
    head.innerHTML = '<span class="convo-list-gname">group-heading-r3-13</span>';
    sec.appendChild(head);
    const tree = document.createElement('div');
    tree.className = 'convo-list-tree';
    tree.appendChild(makeAgentRowEl({ key: 'H1', title: 'heading-child-1', when: '1m', sub: 'Sub 1' }));
    tree.appendChild(makeAgentRowEl({ key: 'H2', title: 'heading-child-2', when: '2m', sub: 'Sub 2' }));
    sec.appendChild(tree);
    root.appendChild(sec);
    runFlip(q);

    let maxOp = 0;
    let visibleSamples = 0;
    let totalSamples = 0;
    for (let step = 0; step < 12; step++) {
      spacer.style.height = step % 2 === 0 ? '48px' : '0px';
      runFlip(q);
      for (let t = 0; t < 4; t++) {
        await new Promise((r) => setTimeout(r, 25));
        const op = parseFloat(getComputedStyle(head).opacity);
        totalSamples++;
        if (op > maxOp) maxOp = op;
        if (op > 0.5) visibleSamples++;
      }
    }
    return {
      maxOp: Number(maxOp.toFixed(3)),
      visibleRatio: Number((visibleSamples / Math.max(1, totalSamples)).toFixed(3)),
    };
  }

  // Item 11: Reverse 1000 rows; measure useFlip cost and verify zero offscreen animations.
  if (scenario === 'perf-1000-reverse' || scenario === 'perf-1000-block-swap') {
    root.innerHTML = '';
    const frag = document.createDocumentFragment();
    for (let i = 0; i < 1000; i++) {
      const d = document.createElement('div');
      d.className = 'test-perf-row';
      d.dataset.flip = 'k' + i;
      d.textContent = 'Agent row #' + i;
      frag.appendChild(d);
    }
    root.appendChild(frag);
    runFlip(q);

    // Warm one layout + measure 3 runs and take median (layout already done before
    // useLayoutEffect's own work, plus report total including layout).
    const flipTimes = [];
    let animCount = 0;
    let offscreenAnims = 0;
    for (let runIdx = 0; runIdx < 3; runIdx++) {
      const kids = [...root.children];
      const next = scenario === 'perf-1000-reverse'
        ? kids.reverse()
        : [...kids.slice(500), ...kids.slice(0, 500)];
      const f = document.createDocumentFragment();
      for (const el of next) f.appendChild(el);
      root.appendChild(f);
      // Let layout settle (measuring useFlip's own work cleanly).
      void root.offsetHeight;
      const t0 = performance.now();
      runFlip(q);
      flipTimes.push(performance.now() - t0);
      if (runIdx === 0) {
        const scrollerRect = root.parentElement.getBoundingClientRect();
        for (const el of root.children) {
          const anims = el.getAnimations().filter((a) => a.id === 'flip' || a.id === 'flip-emph');
          if (anims.length > 0) {
            animCount += anims.length;
            const r = el.getBoundingClientRect();
            if (r.bottom <= scrollerRect.top || r.top >= scrollerRect.bottom) {
              offscreenAnims += anims.length;
            }
          }
        }
      }
      // Wait for animations to finish before next iteration.
      await new Promise((r) => setTimeout(r, 170));
    }
    flipTimes.sort((a, b) => a - b);
    return {
      medianMs: Number(flipTimes[1].toFixed(2)),
      maxMs: Number(flipTimes[2].toFixed(2)),
      animCount,
      offscreenAnims,
    };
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
    runFlip(q + '-changed');
    const quietAnims = [...root.querySelectorAll('[data-flip]')].reduce((n, el) => n + el.getAnimations().length, 0);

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

      // 1. Group + parent/child swap: NO row slides, zero text overlap, never hidden.
      const gSwap = await evalJson(`window.__runFlipScenario('group-and-children-swap', ${vp.w})`)
      assert.ok(gSwap.frameCount >= 5, `${vp.w}px group swap must sample multiple frames`)
      assert.equal(gSwap.overlapFrames, 0, `${vp.w}px group swap overlapped: ${JSON.stringify(gSwap.firstOverlap)}`)
      assert.equal(gSwap.slidKeys.length, 0, `${vp.w}px group swap must not slide rows on reorder (slid=${JSON.stringify(gSwap.slidKeys)})`)
      for (const [k, op] of Object.entries(gSwap.minOpacity)) {
        assert.ok(op >= 0.4, `${vp.w}px group swap must never hide row ${k} (minOpacity=${op})`)
      }
      assert.ok(gSwap.restAllOpaque, `${vp.w}px group swap must settle cleanly`)

      // 1b. Pinned flat section reorder with two parent+child groups: zero overlap on every frame.
      const pinSwap = await evalJson(`window.__runFlipScenario('pinned-flat-reorder-with-children', ${vp.w})`)
      assert.ok(pinSwap.frameCount >= 5, `${vp.w}px pinned flat swap must sample multiple frames`)
      assert.equal(pinSwap.overlapFrames, 0, `${vp.w}px pinned flat swap overlapped: ${JSON.stringify(pinSwap.firstOverlap)}`)
      assert.equal(pinSwap.slidKeys.length, 0, `${vp.w}px pinned flat swap must not slide rows on reorder`)
      assert.ok(pinSwap.restAllOpaque, `${vp.w}px pinned flat swap must settle cleanly`)

      // 1c. Parent row height growth above child rows: zero text overlap on every frame.
      const growRes = await evalJson(`window.__runFlipScenario('parent-height-growth-above-child', ${vp.w})`)
      assert.ok(growRes.frameCount >= 5, `${vp.w}px parent height growth must sample multiple frames`)
      assert.equal(growRes.overlapFrames, 0, `${vp.w}px parent height growth overlapped: ${JSON.stringify(growRes.firstOverlap)}`)
      assert.ok(growRes.restAllOpaque, `${vp.w}px parent height growth must settle cleanly`)

      // 2. Parent+child block swap inside same group: NO slide, zero overlap.
      const pSwap = await evalJson(`window.__runFlipScenario('parent-children-swap', ${vp.w})`)
      assert.equal(pSwap.overlapFrames, 0, `${vp.w}px parent swap overlapped: ${JSON.stringify(pSwap.firstOverlap)}`)
      assert.equal(pSwap.slidKeys.length, 0, `${vp.w}px parent swap must not slide`)
      assert.ok(pSwap.restAllOpaque, `${vp.w}px parent swap must settle cleanly`)

      // 3. Item 15a: Order-preserving insert of unmarked new row above sliding rows.
      const insOnly = await evalJson(`window.__runFlipScenario('item15-insert-unmarked-above-sliding', ${vp.w})`)
      assert.equal(insOnly.overlapFrames, 0, `${vp.w}px item15 insert-above-sliding overlapped: ${JSON.stringify(insOnly.firstOverlap)}`)
      assert.ok(
        insOnly.slidKeys.includes('r:r1') && insOnly.slidKeys.includes('r:r2'),
        `${vp.w}px order-preserving insert must slide existing rows down (slid=${JSON.stringify(insOnly.slidKeys)})`,
      )
      assert.ok(insOnly.minOpacity['r:e-new'] < 0.5, `${vp.w}px unmarked new row must fade in after slide clears (minOp=${insOnly.minOpacity['r:e-new']})`)
      assert.ok(insOnly.restAllOpaque, `${vp.w}px item15 insert must settle cleanly`)

      // 4. Item 15b: ABCD -> EABDC (unmarked new row + reorder).
      const insReord = await evalJson(`window.__runFlipScenario('item15-insert-and-reorder', ${vp.w})`)
      assert.equal(insReord.overlapFrames, 0, `${vp.w}px item15 EABDC overlapped: ${JSON.stringify(insReord.firstOverlap)}`)
      assert.equal(insReord.slidKeys.length, 0, `${vp.w}px item15 EABDC must not slide`)
      assert.ok(insReord.restAllOpaque, `${vp.w}px item15 EABDC must settle cleanly`)

      // 5. Hosts.tsx reorder + insert-at-top.
      const hSwap = await evalJson(`window.__runFlipScenario('hosts-reorder', ${vp.w})`)
      assert.equal(hSwap.overlapFrames, 0, `${vp.w}px hosts-reorder overlapped: ${JSON.stringify(hSwap.firstOverlap)}`)
      assert.equal(hSwap.slidKeys.length, 0, `${vp.w}px hosts-reorder must not slide on reorder`)
      assert.ok(hSwap.restAllOpaque)

      const hIns = await evalJson(`window.__runFlipScenario('hosts-insert-top', ${vp.w})`)
      assert.equal(hIns.overlapFrames, 0, `${vp.w}px hosts-insert-top overlapped: ${JSON.stringify(hIns.firstOverlap)}`)
      assert.ok(hIns.slidKeys.includes('l:s1') && hIns.slidKeys.includes('l:s2'), `${vp.w}px hosts-insert-top must slide existing sessions down`)
      assert.ok(hIns.minOpacity['l:s-new'] < 0.5, `${vp.w}px hosts-insert-top new session must fade in after slide`)
      assert.ok(hIns.restAllOpaque)

      console.log(`browser check ${vp.w}px: PASS (groupSwap=${gSwap.frameCount}f, parentSwap=${pSwap.frameCount}f, item15Slide=${insOnly.frameCount}f, item15Reord=${insReord.frameCount}f, hosts=${hSwap.frameCount}f/${hIns.frameCount}f)`)
    }

    // 6. Items 11, 12, 13 & guards at 390px.
    await cdp('Emulation.setDeviceMetricsOverride', { width: 390, height: 844, deviceScaleFactor: 2, mobile: true })
    await waitViewportReady(evalJson, 390, 844, { mobile: true })

    // Item 12: repeated reorders every 100ms must never hide row C.
    const r12 = await evalJson(`window.__runFlipScenario('item12-repeated-reorders-never-hide', 390)`)
    assert.ok(r12.minOpC >= 0.4, `Item 12: row C must never be hidden (minOpC=${r12.minOpC})`)
    assert.ok(r12.maxOpC >= 0.95, `Item 12: row C emphasis must finish without restarting endlessly (maxOpC=${r12.maxOpC})`)

    // Item 13a & 13b: rapid double reorder and slide interrupted by reorder.
    const r13a = await evalJson(`window.__runFlipScenario('item13-rapid-double-reorder', 390)`)
    assert.equal(r13a.overlapFrames, 0, `Item 13a overlapped: ${JSON.stringify(r13a.firstOverlap)}`)
    assert.equal(r13a.slidKeys.length, 0, `Item 13a must not slide`)
    assert.ok(r13a.restAllOpaque)

    const r13b = await evalJson(`window.__runFlipScenario('item13-slide-interrupted-by-reorder', 390)`)
    assert.equal(r13b.overlapFrames, 0, `Item 13b overlapped: ${JSON.stringify(r13b.firstOverlap)}`)
    assert.ok(r13b.restAllOpaque)

    // Review2 Item 12: consecutive inserts 17ms apart (AB -> XAB -> YXAB) must never overlap.
    const r3Item12 = await evalJson(`window.__runFlipScenario('r3-item12-consecutive-inserts', 390)`)
    assert.equal(r3Item12.overlapFrames, 0, `Review2 Item 12 overlapped: ${JSON.stringify(r3Item12.firstOverlap)}`)
    assert.ok(r3Item12.restAllOpaque, 'Review2 Item 12 must settle cleanly')

    // Review2 Item 13: heading with data-flip-fade moved every 100ms for 1.2s must stay visible.
    const r3Item13 = await evalJson(`window.__runFlipScenario('r3-item13-heading-repeated-moves', 390)`)
    assert.ok(r3Item13.maxOp >= 0.95, `Review2 Item 13: heading stayed invisible (maxOp=${r3Item13.maxOp}, visibleRatio=${r3Item13.visibleRatio})`)
    assert.ok(r3Item13.visibleRatio >= 0.35, `Review2 Item 13: heading visible ratio too low (${r3Item13.visibleRatio})`)

    // Item 11: 1000-row reverse & 500+500 block swap stay below 10 ms and create 0 offscreen animations.
    const r11Rev = await evalJson(`window.__runFlipScenario('perf-1000-reverse', 390)`)
    assert.equal(r11Rev.offscreenAnims, 0, `Item 11 reverse created offscreen animations: ${r11Rev.offscreenAnims}`)
    assert.ok(r11Rev.animCount > 0 && r11Rev.animCount <= 25, `Item 11 reverse expected only visible row animations, got ${r11Rev.animCount}`)
    assert.ok(r11Rev.medianMs < 10, `Item 11 reverse cost too high: median=${r11Rev.medianMs}ms (max=${r11Rev.maxMs}ms), want < 10ms`)

    const r11Blk = await evalJson(`window.__runFlipScenario('perf-1000-block-swap', 390)`)
    assert.equal(r11Blk.offscreenAnims, 0, `Item 11 block swap created offscreen animations: ${r11Blk.offscreenAnims}`)
    assert.ok(r11Blk.animCount > 0 && r11Blk.animCount <= 25, `Item 11 block swap expected only visible animations, got ${r11Blk.animCount}`)
    assert.ok(r11Blk.medianMs < 10, `Item 11 block swap cost too high: median=${r11Blk.medianMs}ms (max=${r11Blk.maxMs}ms), want < 10ms`)

    // Guards: settle, quiet, hidden, reduced-motion.
    const settleRes = await evalJson(`window.__runFlipScenario('settle-first-second', 390)`)
    assert.equal(settleRes.animCount, 0, 'first second must not animate')

    const quietRes = await evalJson(`window.__runFlipScenario('quiet-and-hidden', 390)`)
    assert.equal(quietRes.quietAnims, 0, 'quiet change must not animate')
    assert.equal(quietRes.hiddenAnims, 0, 'hidden page must not animate')

    await cdp('Emulation.setEmulatedMedia', {
      features: [{ name: 'prefers-reduced-motion', value: 'reduce' }],
    })
    const redRes = await evalJson(`window.__runFlipScenario('item15-insert-unmarked-above-sliding', 390)`)
    assert.equal(redRes.slidKeys.length, 0, 'reduced motion must not slide')
    assert.equal(redRes.minOpacity['r:e-new'], 1, 'reduced motion must not fade')

    console.log(
      `items 11-13 & guards: PASS (item12 minOpC=${r12.minOpC} maxOpC=${r12.maxOpC}, ` +
      `item11 reverse=${r11Rev.medianMs}ms/${r11Rev.animCount}anims, blockSwap=${r11Blk.medianMs}ms/${r11Blk.animCount}anims)`,
    )
  } finally {
    if (ws) ws.close()
    await stopProcessGroup(proc)
    server.close()
    try {
      rmSync(chromeUserDataDir, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 })
    } catch {
      // ignore race with Chromium helper processes
    }
  }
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
