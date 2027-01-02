import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import net from 'node:net'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitGeometryStable, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
const convoSrc = readFileSync(join(webDir, 'src/terminal/Conversation.tsx'), 'utf8')
const agentTabsSrc = readFileSync(join(webDir, 'src/pages/agentTabs.tsx'), 'utf8')
const agentsChatSrc = readFileSync(join(webDir, 'src/pages/AgentsChat.tsx'), 'utf8')

// 1. Extract and compile the real computePickerPlacement from Conversation.tsx
function extractComputePickerPlacementJs() {
  const start = convoSrc.indexOf('export function computePickerPlacement(')
  assert.ok(start >= 0, 'computePickerPlacement must be exported from Conversation.tsx')
  const end = convoSrc.indexOf('\nfunction findAgentGroupAttr(', start)
  assert.ok(end > start, 'unable to locate end of computePickerPlacement')
  const fnTs = convoSrc.slice(start, end)
  const typesStart = convoSrc.indexOf('export type PickerRect =')
  const typesTs = typesStart >= 0 && typesStart < start ? convoSrc.slice(typesStart, start) : ''
  const compiled = ts.transpileModule(typesTs + '\n' + fnTs, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
  return compiled.replace(/export function computePickerPlacement/, 'function computePickerPlacement')
}

const placementJs = extractComputePickerPlacementJs()
const computePickerPlacement = new Function(`${placementJs}\nreturn computePickerPlacement;`)()

// 2. Source-level invariants (Issue #2 CSS scoping + Issue #6 event/portal wiring)
function runSourceAndUnitChecks() {
  // Issue #2: historical .convo-ask-item rules must NOT leak unscoped .convo-ask-q/.convo-ask-opts/.convo-ask-opt/.convo-ask-desc
  const itemIdx = termCss.indexOf('.convo-ask-item {')
  assert.ok(itemIdx > 0, 'terminal.css must contain .convo-ask-item')
  const planIdx = termCss.indexOf('.convo-ask-plan {', itemIdx)
  assert.ok(planIdx > itemIdx, 'terminal.css must contain .convo-ask-plan after .convo-ask-item')
  const itemSection = termCss.slice(itemIdx, planIdx)
  assert.match(itemSection, /\.convo-ask-item\s*>\s*\.convo-ask-q\s*\{/, 'historical .convo-ask-q must be scoped under .convo-ask-item')
  assert.match(itemSection, /\.convo-ask-item\s+\.convo-ask-opts\s*\{/, 'historical .convo-ask-opts must be scoped under .convo-ask-item')
  assert.match(itemSection, /\.convo-ask-item\s+\.convo-ask-opt\s*\{/, 'historical .convo-ask-opt must be scoped under .convo-ask-item')
  assert.match(itemSection, /\.convo-ask-item\s+\.convo-ask-desc\s*\{/, 'historical .convo-ask-desc must be scoped under .convo-ask-item')
  assert.doesNotMatch(itemSection, /\n\.convo-ask-(?:q|opts|opt|desc)\s*\{/, 'historical section must not define unscoped .convo-ask-q/opts/opt/desc')

  // Issue #6: AgentTabBar passes trigger element to onNew; AgentsChat dispatches OpenPickerDetail; Conversation portals Picker
  assert.match(agentTabsSrc, /export const dispatchOpenPicker\s*=/, 'agentTabs.tsx must export dispatchOpenPicker')
  assert.match(agentTabsSrc, /onClick=\{\(e\)\s*=>\s*p\.onNew\(e\.currentTarget\)\}/, 'AgentTabBar [+] button must pass e.currentTarget to onNew')
  assert.match(agentsChatSrc, /onNew=\{\(el\)\s*=>\s*newTab\(g\.id,\s*el\)\}/, 'AgentsChat must pass group id and button element to newTab')
  assert.match(agentsChatSrc, /const newTab\s*=\s*\(groupId\?: string,\s*_anchor\?: HTMLElement \| null\)\s*=>\s*\{\s*openDraftTab\(groupId\)/, 'AgentsChat newTab must open inline draft tab for groupId')
  assert.match(convoSrc, /createPortal\(content,\s*portalHost\)/, 'Picker must portal into .agents-chat host when present')
  assert.match(convoSrc, /querySelectorAll<HTMLElement>\('\[data-agent-group\]'\)/, 'Picker ResizeObserver must observe [data-agent-group] bars for split ratio changes')
  assert.match(convoSrc, /querySelectorAll<HTMLElement>\('\[data-agent-group-body\]'\)/, 'Picker ResizeObserver must observe [data-agent-group-body] slots for vertical split changes')
  assert.match(convoSrc, /if\s*\(trigger\?\.anchorEl\s*&&\s*trigger\.anchorEl\.isConnected\)\s*\{\s*ro\.observe\(trigger\.anchorEl\)/, 'Picker ResizeObserver must observe connected anchorEl')

  // Pure placement unit checks across desktop, split, narrow split, vertical split, open sidebar
  const host1440 = { left: 0, top: 0, right: 1440, bottom: 900, width: 1440, height: 900 }
  const bounds1440 = { left: 48, top: 0, right: 1440, bottom: 874, width: 1392, height: 874 }
  const leftPane1440 = { left: 48, top: 0, right: 744, bottom: 38, width: 696, height: 38 }
  const rightPane1440 = { left: 744, top: 0, right: 1440, bottom: 38, width: 696, height: 38 }

  // Right pane [≡+] with 1 tab (button at x=964)
  const pRight1 = computePickerPlacement({
    hostRect: host1440,
    boundsRect: bounds1440,
    paneRect: rightPane1440,
    anchorRect: { left: 964, top: 5, right: 992, bottom: 33, width: 28, height: 28 },
    vAnchorRect: rightPane1440,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pRight1.left, 964)
  assert.equal(pRight1.top, 44)
  assert.ok(pRight1.left >= rightPane1440.left + 12 && pRight1.left + 420 <= rightPane1440.right - 12, 'right pane 1-tab picker must stay inside right pane')

  // Right pane [≡+] with many tabs (button near right edge x=1380) -> clamped inside right edge
  const pRightMany = computePickerPlacement({
    hostRect: host1440,
    boundsRect: bounds1440,
    paneRect: rightPane1440,
    anchorRect: { left: 1380, top: 5, right: 1408, bottom: 33, width: 28, height: 28 },
    vAnchorRect: rightPane1440,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pRightMany.left, 1008)
  assert.equal(pRightMany.left + 420, 1428)

  // Left pane [≡+] with many tabs (button at x=700) -> clamped inside left pane, never crosses divider
  const pLeftMany = computePickerPlacement({
    hostRect: host1440,
    boundsRect: bounds1440,
    paneRect: leftPane1440,
    anchorRect: { left: 700, top: 5, right: 728, bottom: 33, width: 28, height: 28 },
    vAnchorRect: leftPane1440,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pLeftMany.left, 312)
  assert.ok(pLeftMany.left + 420 <= leftPane1440.right - 12, 'left pane picker must not spill into right pane')

  // Keyboard Cmd+P with right pane focused (no anchorRect) -> anchors at right pane left + 12
  const pRightKey = computePickerPlacement({
    hostRect: host1440,
    boundsRect: bounds1440,
    paneRect: rightPane1440,
    anchorRect: null,
    vAnchorRect: rightPane1440,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pRightKey.left, 756)
  assert.equal(pRightKey.top, 44)

  // Narrow tablet split (820px, right pane 386px < 444px) -> right-aligned to right pane without overflow
  const host820 = { left: 0, top: 0, right: 820, bottom: 1024, width: 820, height: 1024 }
  const bounds820 = { left: 48, top: 0, right: 820, bottom: 998, width: 772, height: 998 }
  const rightPane820 = { left: 434, top: 0, right: 820, bottom: 38, width: 386, height: 38 }
  const pRight820 = computePickerPlacement({
    hostRect: host820,
    boundsRect: bounds820,
    paneRect: rightPane820,
    anchorRect: { left: 640, top: 5, right: 668, bottom: 33, width: 28, height: 28 },
    vAnchorRect: rightPane820,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pRight820.left, 388)
  assert.ok(pRight820.left >= bounds820.left + 12 && pRight820.left + 420 <= bounds820.right - 12)

  // Vertical split: bottom pane tab bar near y=450 -> opens below bottom bar and fits above status bar
  const bottomBar = { left: 48, top: 450, right: 1280, bottom: 488, width: 1232, height: 38 }
  const pVBottom = computePickerPlacement({
    hostRect: { left: 0, top: 0, right: 1280, bottom: 900, width: 1280, height: 900 },
    boundsRect: { left: 48, top: 0, right: 1280, bottom: 874, width: 1232, height: 874 },
    paneRect: bottomBar,
    anchorRect: { left: 260, top: 455, right: 288, bottom: 483, width: 28, height: 28 },
    vAnchorRect: bottomBar,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pVBottom.top, 494)
  assert.ok(pVBottom.top + pVBottom.maxHeight <= 874 - 8)

  // Vertical split: bottom pane dragged very short (tab bar at y=720) -> flips above tab bar cleanly
  const shortBottomBar = { left: 48, top: 720, right: 1280, bottom: 758, width: 1232, height: 38 }
  const pVShort = computePickerPlacement({
    hostRect: { left: 0, top: 0, right: 1280, bottom: 900, width: 1280, height: 900 },
    boundsRect: { left: 48, top: 0, right: 1280, bottom: 874, width: 1232, height: 874 },
    paneRect: shortBottomBar,
    anchorRect: { left: 260, top: 725, right: 288, bottom: 753, width: 28, height: 28 },
    vAnchorRect: shortBottomBar,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.ok(pVShort.top + pVShort.maxHeight <= shortBottomBar.top, 'short bottom pane flips picker above tab bar')
  assert.ok(pVShort.top >= 8)

  // P2-1: Vertical split top pane (1440x900, 50/50 -> top pane bottom=437): maxHeight constrained to top pane (< 437) so it does not cover bottom tab bar
  const vTopBar = { left: 48, top: 0, right: 1440, bottom: 38, width: 1392, height: 38 }
  const vTopBody = { left: 48, top: 38, right: 1440, bottom: 437, width: 1392, height: 399 }
  const pVTop = computePickerPlacement({
    hostRect: host1440,
    boundsRect: bounds1440,
    paneRect: vTopBar,
    paneBodyRect: vTopBody,
    anchorRect: { left: 260, top: 5, right: 288, bottom: 33, width: 28, height: 28 },
    vAnchorRect: vTopBar,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pVTop.top, 44)
  assert.equal(pVTop.maxHeight, 385)
  assert.ok(pVTop.top + pVTop.maxHeight <= vTopBody.bottom - 8, 'vertical split top pane picker must not cross divider into bottom pane')

  // P2-1 edge: Vertical split top pane dragged very flat (bottom=220 -> avail 168 < 220) relaxes maxHeight to boundsRect so list stays usable
  const vTopFlatBody = { left: 48, top: 38, right: 1440, bottom: 220, width: 1392, height: 182 }
  const pVTopFlat = computePickerPlacement({
    hostRect: host1440,
    boundsRect: bounds1440,
    paneRect: vTopBar,
    paneBodyRect: vTopFlatBody,
    anchorRect: { left: 260, top: 5, right: 288, bottom: 33, width: 28, height: 28 },
    vAnchorRect: vTopBar,
    pickerWidth: 420,
    preferredMaxHeight: 600,
  })
  assert.equal(pVTopFlat.top, 44)
  assert.equal(pVTopFlat.maxHeight, 600)

  console.log('notion-chatui: source & placement unit checks passed')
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

// Minimal RFC 6455 text WebSocket fallback so Node 20 (without --experimental-websocket) can talk to local CDP.
function openCdpSocket(wsUrl) {
  if (typeof globalThis.WebSocket === 'function') {
    return new Promise((resolve, reject) => {
      const ws = new globalThis.WebSocket(wsUrl)
      ws.addEventListener('open', () => resolve({
        send: (str) => ws.send(str),
        onMessage: (fn) => ws.addEventListener('message', (ev) => fn(String(ev.data))),
        close: () => { try { ws.close() } catch {} },
      }), { once: true })
      ws.addEventListener('error', (ev) => reject(new Error(`CDP WS error: ${ev?.message || 'error'}`)), { once: true })
    })
  }
  return new Promise((resolve, reject) => {
    const u = new URL(wsUrl)
    const key = randomBytes(16).toString('base64')
    const sock = net.createConnection({ host: u.hostname, port: Number(u.port) }, () => {
      sock.write(
        `GET ${u.pathname}${u.search} HTTP/1.1\r\n` +
        `Host: ${u.host}\r\n` +
        `Upgrade: websocket\r\n` +
        `Connection: Upgrade\r\n` +
        `Sec-WebSocket-Key: ${key}\r\n` +
        `Sec-WebSocket-Version: 13\r\n\r\n`,
      )
    })
    let upgraded = false
    let buf = Buffer.alloc(0)
    const listeners = []
    const send = (str) => {
      const payload = Buffer.from(str, 'utf8')
      const mask = randomBytes(4)
      let header
      if (payload.length < 126) {
        header = Buffer.alloc(2)
        header[0] = 0x81
        header[1] = 0x80 | payload.length
      } else if (payload.length < 65536) {
        header = Buffer.alloc(4)
        header[0] = 0x81
        header[1] = 0x80 | 126
        header.writeUInt16BE(payload.length, 2)
      } else {
        header = Buffer.alloc(10)
        header[0] = 0x81
        header[1] = 0x80 | 127
        header.writeBigUInt64BE(BigInt(payload.length), 2)
      }
      const masked = Buffer.alloc(payload.length)
      for (let i = 0; i < payload.length; i++) masked[i] = payload[i] ^ mask[i & 3]
      sock.write(Buffer.concat([header, mask, masked]))
    }
    let fragBuf = []
    const drainFrames = () => {
      while (buf.length >= 2) {
        const b0 = buf[0]
        const b1 = buf[1]
        const fin = (b0 & 0x80) !== 0
        const opcode = b0 & 0x0f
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
        if (opcode === 0x8) {
          sock.end()
          return
        }
        if (opcode === 0x9) continue // ping
        if (opcode === 0x1 || opcode === 0x0) {
          fragBuf.push(payload)
          if (fin) {
            const text = Buffer.concat(fragBuf).toString('utf8')
            fragBuf = []
            for (const fn of listeners) fn(text)
          }
        }
      }
    }
    sock.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      if (!upgraded) {
        const end = buf.indexOf('\r\n\r\n')
        if (end < 0) return
        const head = buf.subarray(0, end).toString('utf8')
        const expected = createHash('sha1').update(key + '258EAFA5-E914-47DA-95CA-C5AB0DC85B11').digest('base64')
        if (!head.includes(expected)) {
          sock.destroy()
          return reject(new Error(`CDP WS handshake failed: ${head}`))
        }
        upgraded = true
        buf = buf.subarray(end + 4)
        resolve({
          send,
          onMessage: (fn) => listeners.push(fn),
          close: () => { try { sock.destroy() } catch {} },
        })
        drainFrames()
        return
      }
      drainFrames()
    })
    sock.on('error', (err) => {
      if (!upgraded) reject(err)
    })
  })
}

async function runBrowserChecks(bin) {
  const shotsDir = process.env.SHOTS_DIR || ''
  if (shotsDir) mkdirSync(shotsDir, { recursive: true })

  const html = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}</style>
<style>
  :root {
    --font-ui: "Inter", "Noto Sans CJK SC", system-ui, sans-serif;
    --font-mono: "JetBrains Mono", "Noto Sans Mono CJK SC", monospace;
    --wb-rail: 48px;
    --wb-status: 26px;
  }
  html, body { margin: 0; padding: 0; height: 100%; font-family: var(--font-ui); }
  .stage-ask {
    padding: 20px;
    min-height: 100vh;
    box-sizing: border-box;
    display: flex;
    flex-direction: column;
    gap: 16px;
    background: var(--term-bg);
    color: var(--term-fg);
  }
  .stage-ask-col {
    width: min(760px, 100%);
    margin: 0 auto;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }
  .mock-rail {
    position: absolute; left: 0; top: 0; bottom: var(--wb-status); width: var(--wb-rail);
    background: var(--term-chrome); border-right: 1px solid var(--term-line); z-index: 30;
  }
  .mock-status {
    position: absolute; left: 0; right: 0; bottom: 0; height: var(--wb-status);
    background: var(--term-chrome); border-top: 1px solid var(--term-line); z-index: 30;
    display: flex; align-items: center; padding: 0 12px; font-size: 12px; color: var(--term-fg-3);
  }
  .mock-convo-body {
    flex: 1; padding: 16px; color: var(--term-fg-2); font-size: 14px; line-height: 22px;
  }
</style>
<script>
${placementJs}

function rect(el) {
  const r = el.getBoundingClientRect();
  return { left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height };
}

function firstLineCenterY(el) {
  const range = document.createRange();
  range.selectNodeContents(el);
  const rects = [...range.getClientRects()].filter((r) => r.width > 0.5 && r.height > 0.5);
  if (!rects.length) {
    const r = el.getBoundingClientRect();
    return r.top + r.height / 2;
  }
  const firstTop = Math.min(...rects.map((r) => r.top));
  const firstLine = rects.filter((r) => Math.abs(r.top - firstTop) <= 3);
  const top = Math.min(...firstLine.map((r) => r.top));
  const bottom = Math.max(...firstLine.map((r) => r.bottom));
  return (top + bottom) / 2;
}

window.__renderAskCards = function(theme) {
  document.documentElement.className = theme === 'dark' ? 'dark term-dark' : 'light';
  document.body.innerHTML =
    '<div class="term-root ' + theme + ' stage-ask" style="position:relative;height:auto;min-height:100vh;">' +
      '<div class="stage-ask-col">' +
        '<div class="convo-ask" id="card-single" role="group" aria-label="Run this command?">' +
          '<div class="convo-ask-q">Run this command?</div>' +
          '<pre class="convo-pre convo-ask-block">ssh ihainan@dev2.zgci.org "docker ps --format \\"{{.Names}}\\\\t{{.Status}}\\""</pre>' +
          '<div class="convo-ask-opts" role="group">' +
            '<button type="button" class="convo-ask-opt" id="opt-single-1">' +
              '<span class="convo-ask-key is-num" aria-hidden="true">1</span>' +
              '<span class="convo-ask-what"><span class="convo-ask-label">Yes, run command</span></span>' +
            '</button>' +
            '<button type="button" class="convo-ask-opt" id="opt-single-2">' +
              '<span class="convo-ask-key is-num" aria-hidden="true">2</span>' +
              '<span class="convo-ask-what"><span class="convo-ask-label">No, cancel</span></span>' +
            '</button>' +
            '<button type="button" class="convo-ask-opt is-sending" id="opt-sending">' +
              '<span class="convo-ask-key is-num" aria-hidden="true">3</span>' +
              '<span class="convo-ask-what"><span class="convo-ask-label">允许本次执行并记录回执</span></span>' +
              '<span class="convo-ask-sending-tag" id="sending-tag">Sending…</span>' +
            '</button>' +
          '</div>' +
          '<p class="convo-ask-keys">Click the card to use 1–3, Esc to leave</p>' +
        '</div>' +

        '<div class="convo-ask" id="card-multi" role="group" aria-label="Choose deployment option">' +
          '<div class="convo-ask-q">请选择部署与确认策略</div>' +
          '<div class="convo-ask-opts" role="group">' +
            '<button type="button" class="convo-ask-opt" id="opt-desc">' +
              '<span class="convo-ask-key is-num" aria-hidden="true">1</span>' +
              '<span class="convo-ask-what">' +
                '<span class="convo-ask-label">Yes, allow and remember for this workspace</span>' +
                '<span class="convo-ask-desc is-lasting">Applies beyond this single tool invocation and saves a rule in project settings.</span>' +
              '</span>' +
            '</button>' +
            '<button type="button" class="convo-ask-opt" id="opt-wrap">' +
              '<span class="convo-ask-key is-num" aria-hidden="true">2</span>' +
              '<span class="convo-ask-what">' +
                '<span class="convo-ask-label">允许执行包含完整参数校验、回滚脚本验证与多节点健康探测的复合上线流程命令</span>' +
              '</span>' +
            '</button>' +
          '</div>' +
        '</div>' +

        '<dl class="convo-ask-answers is-card" id="hist-card">' +
          '<div class="convo-ask-item">' +
            '<dt class="convo-ask-q">' +
              '<span class="convo-ask-idx">1</span>' +
              '<span class="convo-ask-hdr">Scope</span>' +
              '<span class="convo-ask-q-text">Which cluster should receive the rollout?</span>' +
            '</dt>' +
            '<ul class="convo-ask-opts" id="hist-opts">' +
              '<li class="convo-ask-opt" id="hist-opt-1">' +
                '<span class="convo-ask-opt-num">1</span>' +
                '<span class="convo-ask-opt-main">' +
                  '<span class="convo-ask-opt-label">Test cluster</span>' +
                  '<span class="convo-ask-rec-pill">Recommended</span>' +
                  '<span class="convo-ask-desc">Verify before production</span>' +
                '</span>' +
              '</li>' +
              '<li class="convo-ask-opt" id="hist-opt-2">' +
                '<span class="convo-ask-opt-num">2</span>' +
                '<span class="convo-ask-opt-main">' +
                  '<span class="convo-ask-opt-label">Production cluster</span>' +
                '</span>' +
              '</li>' +
            '</ul>' +
          '</div>' +
        '</dl>' +
      '</div>' +
    '</div>';

  const measureSingle = (id) => {
    const btn = document.getElementById(id);
    const key = btn.querySelector('.convo-ask-key');
    const label = btn.querySelector('.convo-ask-label');
    const br = rect(btn);
    const kr = rect(key);
    const lr = rect(label);
    const cs = getComputedStyle(btn);
    const lcs = getComputedStyle(label);
    const btnCenterY = br.top + br.height / 2;
    const keyCenterY = kr.top + kr.height / 2;
    const labelCenterY = lr.top + lr.height / 2;
    return {
      height: br.height,
      fontSize: parseFloat(lcs.fontSize),
      padTop: parseFloat(cs.paddingTop),
      padBottom: parseFloat(cs.paddingBottom),
      keyDelta: Math.abs(keyCenterY - btnCenterY),
      labelDelta: Math.abs(labelCenterY - btnCenterY),
      keyLabelDelta: Math.abs(keyCenterY - labelCenterY),
      overflowX: btn.scrollWidth > btn.clientWidth + 1,
    };
  };

  const optSending = document.getElementById('opt-sending');
  const sendKeyR = rect(optSending.querySelector('.convo-ask-key'));
  const sendTagR = rect(document.getElementById('sending-tag'));
  const sendLblR = rect(optSending.querySelector('.convo-ask-label'));

  const measureMulti = (id) => {
    const btn = document.getElementById(id);
    const key = btn.querySelector('.convo-ask-key');
    const label = btn.querySelector('.convo-ask-label');
    const br = rect(btn);
    const kr = rect(key);
    const cs = getComputedStyle(btn);
    const keyCenterY = kr.top + kr.height / 2;
    const firstLineY = firstLineCenterY(label);
    return {
      height: br.height,
      padTop: parseFloat(cs.paddingTop),
      padBottom: parseFloat(cs.paddingBottom),
      keyFirstLineDelta: Math.abs(keyCenterY - firstLineY),
      overflowX: btn.scrollWidth > btn.clientWidth + 1,
    };
  };

  const hist1 = document.getElementById('hist-opt-1');
  const hist2 = document.getElementById('hist-opt-2');
  const histOpts = document.getElementById('hist-opts');

  return {
    docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    single1: measureSingle('opt-single-1'),
    single2: measureSingle('opt-single-2'),
    sending: {
      ...measureSingle('opt-sending'),
      tagKeyDelta: Math.abs((sendTagR.top + sendTagR.height / 2) - (sendKeyR.top + sendKeyR.height / 2)),
      tagOverlapLabel: sendLblR.right > sendTagR.left + 1,
    },
    descOpt: measureMulti('opt-desc'),
    wrapOpt: measureMulti('opt-wrap'),
    hist: {
      opt1Height: rect(hist1).height,
      opt2Height: rect(hist2).height,
      opt2BorderBottom: parseFloat(getComputedStyle(hist2).borderBottomWidth),
      optsBorderTop: parseFloat(getComputedStyle(histOpts).borderTopWidth),
    },
  };
};

window.__renderSplitPicker = function(theme, mode) {
  // mode: 'right-1tab' | 'right-many' | 'left-many' | 'right-key' | 'mobile'
  document.documentElement.className = theme === 'dark' ? 'dark term-dark' : 'light';
  const isMobile = mode === 'mobile';
  const manyTabs = (prefix) =>
    [1, 2, 3, 4, 5, 6].map((i) =>
      '<div class="term-tab has-x' + (i === 4 ? '" aria-current="page"' : '"') + '>' +
        '<button type="button" class="term-tab-main"><span class="term-tab-name">' + prefix + ' ' + i + '</span></button>' +
        '<button type="button" class="term-tab-x">×</button>' +
      '</div>'
    ).join('');
  const oneTab = (name) =>
    '<div class="term-tab has-x" aria-current="page">' +
      '<button type="button" class="term-tab-main"><span class="term-tab-name">' + name + '</span></button>' +
      '<button type="button" class="term-tab-x">×</button>' +
    '</div>';

  const leftTabsHtml = manyTabs('Corral');
  const rightTabsHtml = mode === 'right-many' ? manyTabs('Model Hub') : oneTab('Model Hub Dev');
  const rightFocused = mode !== 'left-many';

  const pickerInner =
    '<div class="list-toolbar">' +
      '<div class="list-search"><input type="text" value="" placeholder="Filter agents" /></div>' +
    '</div>' +
    '<div class="convo-list-groups">' +
      '<div class="convo-list-group">' +
        '<div class="convo-list-head">Pinned · 3</div>' +
        '<button type="button" class="convo-list-row" aria-current="true"><span class="convo-list-text"><span class="convo-list-line"><span class="convo-list-title">Model Hub Dev</span></span></span></button>' +
        '<button type="button" class="convo-list-row"><span class="convo-list-text"><span class="convo-list-line"><span class="convo-list-title">Corral Dev</span></span></span></button>' +
        '<button type="button" class="convo-list-row"><span class="convo-list-text"><span class="convo-list-line"><span class="convo-list-title">ZGCAI Agent Platform</span></span></span></button>' +
      '</div>' +
    '</div>' +
    '<div class="convo-picker-foot"><span><kbd>↑</kbd> <kbd>↓</kbd> to choose</span><span><kbd>↵</kbd> to open</span><span><kbd>Esc</kbd> to close</span><span class="convo-picker-foot-key">⌘P</span></div>';

  if (isMobile) {
    document.body.innerHTML =
      '<div class="term-root agents-chat ' + theme + ' is-stack is-chat" id="agents-root">' +
        '<div class="term-body"><div class="mock-convo-body">Mobile conversation thread</div></div>' +
        '<div class="convo-picker-back" id="picker-back"></div>' +
        '<div class="convo-picker" id="picker-box" role="dialog" aria-modal="true">' +
          '<div class="convo-picker-title"><span>Switch agent</span></div>' +
          pickerInner +
        '</div>' +
      '</div>';
    const box = document.getElementById('picker-box');
    const r = rect(box);
    return {
      viewportW: window.innerWidth,
      viewportH: window.innerHeight,
      picker: r,
      docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    };
  }

  document.body.innerHTML =
    '<div class="term-root agents-chat ' + theme + ' wb-on" id="agents-root">' +
      '<div class="wb-agent-layout">' +
        '<div class="wb-agent-main" id="wb-main">' +
          '<div class="agent-groups is-split" id="agent-groups" style="--split-pct:50%">' +
            '<header data-agent-group="g-left" id="bar-left" class="term-bar agent-group-bar is-slot-0' + (!rightFocused ? ' is-focused' : '') + '">' +
              '<nav class="term-tabs agent-tabs">' + leftTabsHtml + '</nav>' +
              '<button type="button" class="icon-btn term-tab-new" id="btn-left-new" aria-label="New tab">+</button>' +
            '</header>' +
            '<header data-agent-group="g-right" id="bar-right" class="term-bar agent-group-bar is-slot-1' + (rightFocused ? ' is-focused' : '') + '">' +
              '<nav class="term-tabs agent-tabs">' + rightTabsHtml + '</nav>' +
              '<button type="button" class="icon-btn term-tab-new" id="btn-right-new" aria-label="New tab">+</button>' +
            '</header>' +
            '<div class="convo-split-grip agent-split-grip"><span class="convo-split-handle"></span></div>' +
            '<div class="term-body agent-pane-view is-slot-0' + (!rightFocused ? ' is-focused' : '') + '"><div class="convo"><div class="mock-convo-body">Left pane: Corral Dev</div></div></div>' +
            '<div class="term-body agent-pane-view is-slot-1' + (rightFocused ? ' is-focused' : '') + '"><div class="convo"><div class="mock-convo-body">Right pane: Model Hub Dev</div></div></div>' +
            '<div class="term-body agent-group-slot is-slot-0 has-kept" data-agent-group-body="g-left"></div>' +
            '<div class="term-body agent-group-slot is-slot-1 has-kept" data-agent-group-body="g-right"></div>' +
          '</div>' +
        '</div>' +
      '</div>' +
      '<div class="mock-rail"></div>' +
      '<div class="mock-status">Corral · split view</div>' +
      '<div class="convo-picker-back" id="picker-back"></div>' +
      '<div class="convo-picker is-keyed" id="picker-box" role="dialog" aria-modal="true">' + pickerInner + '</div>' +
    '</div>';

  const host = document.getElementById('agents-root');
  const boundsEl = document.getElementById('agent-groups');
  const barLeft = document.getElementById('bar-left');
  const barRight = document.getElementById('bar-right');
  const btnLeft = document.getElementById('btn-left-new');
  const btnRight = document.getElementById('btn-right-new');
  const box = document.getElementById('picker-box');

  const anchorEl = mode === 'left-many' ? btnLeft : mode === 'right-key' ? null : btnRight;
  const paneEl = mode === 'left-many' ? barLeft : barRight;
  const targetGroupId = paneEl.getAttribute('data-agent-group');
  const paneBodyEl = host.querySelector('[data-agent-group-body="' + targetGroupId + '"]');
  const applyPlacement = () => {
    const hostRect = rect(host);
    const boundsRect = rect(boundsEl);
    const paneRect = rect(paneEl);
    const paneBodyRect = paneBodyEl ? rect(paneBodyEl) : null;
    const anchorRect = anchorEl ? rect(anchorEl) : null;
    const measuredW = box.offsetWidth || rect(box).width || 420;
    const preferredMaxH = Math.min(600, Math.max(200, Math.floor(hostRect.height * 0.72)));
    const placement = computePickerPlacement({
      hostRect,
      boundsRect,
      paneRect,
      paneBodyRect,
      anchorRect,
      vAnchorRect: paneRect,
      pickerWidth: measuredW,
      preferredMaxHeight: preferredMaxH,
    });
    box.style.left = placement.left + 'px';
    box.style.top = placement.top + 'px';
    box.style.maxHeight = placement.maxHeight + 'px';
    return { boundsRect, placement, anchorRect };
  };

  if (window.__pickerRo) {
    window.__pickerRo.disconnect();
    window.__pickerRo = null;
  }
  window.__pickerRoFires = 0;
  const ro = new ResizeObserver(() => {
    window.__pickerRoFires++;
    applyPlacement();
  });
  ro.observe(host);
  ro.observe(boundsEl);
  for (const b of host.querySelectorAll('[data-agent-group]')) ro.observe(b);
  for (const s of host.querySelectorAll('[data-agent-group-body]')) ro.observe(s);
  if (anchorEl) ro.observe(anchorEl);
  window.__pickerRo = ro;

  const { boundsRect, placement, anchorRect } = applyPlacement();

  return {
    viewportW: window.innerWidth,
    viewportH: window.innerHeight,
    bounds: boundsRect,
    leftBar: rect(barLeft),
    rightBar: rect(barRight),
    anchor: anchorRect,
    picker: rect(box),
    back: rect(document.getElementById('picker-back')),
    placement,
    docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
  };
};

window.__resizeSplitPct = function(pct) {
  const groups = document.getElementById('agent-groups');
  groups.style.setProperty('--split-pct', pct + '%');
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
  const baseDir = join(homedir(), 'tmp', 'corral-devtools')
  mkdirSync(baseDir, { recursive: true })
  const userDataDir = mkdtempSync(join(baseDir, 'notion-chatui-chrome-'))
  const debugPort = 20000 + Math.floor(Math.random() * 20000)

  const chrome = spawn(
    bin,
    [
      ...testBrowserFlags,
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      `--remote-debugging-port=${debugPort}`,
      `--user-data-dir=${userDataDir}`,
      '--window-size=1440,900',
      'about:blank',
    ],
    { stdio: 'ignore', detached: true },
  )

  let ws = null
  try {
    const target = await waitPageTarget(debugPort, 20000)
    ws = await openCdpSocket(target.webSocketDebuggerUrl)

    let nextId = 1
    const pending = new Map()
    ws.onMessage((raw) => {
      const msg = JSON.parse(raw)
      if (msg.id && pending.has(msg.id)) {
        const { resolve, reject } = pending.get(msg.id)
        pending.delete(msg.id)
        if (msg.error) reject(new Error(msg.error.message || JSON.stringify(msg.error)))
        else resolve(msg.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((resolve, reject) => {
        const id = nextId++
        pending.set(id, { resolve, reject })
        ws.send(JSON.stringify({ id, method, params }))
      })
    const evalJson = async (expr) => {
      const res = await cdp('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true })
      if (res.exceptionDetails) {
        throw new Error(`JS error: ${res.exceptionDetails.text || JSON.stringify(res.exceptionDetails)}`)
      }
      return res.result?.value
    }
    const saveShot = async (name) => {
      if (!shotsDir) return
      const { data } = await cdp('Page.captureScreenshot', { format: 'png' })
      writeFileSync(join(shotsDir, name), Buffer.from(data, 'base64'))
    }

    await cdp('Page.enable')
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await new Promise((r) => setTimeout(r, 300))

    const viewports = [
      { w: 390, h: 844, mobile: true },
      { w: 820, h: 1024, mobile: false },
      { w: 1280, h: 800, mobile: false },
      { w: 1440, h: 900, mobile: false },
      { w: 2560, h: 1440, mobile: false },
    ]

    for (const vp of viewports) {
      await cdp('Emulation.setDeviceMetricsOverride', {
        width: vp.w,
        height: vp.h,
        deviceScaleFactor: 2,
        mobile: vp.mobile,
      })
      await waitViewportReady(evalJson, vp.w, vp.h, { mobile: vp.mobile })

      for (const theme of ['light', 'dark']) {
        // (A) Issue #2: Approval / Question Cards
        const ask = await evalJson(`window.__renderAskCards(${JSON.stringify(theme)})`)
        const tag = `${vp.w}x${vp.h}-${theme}`
        assert.equal(ask.docOverflowX, false, `${tag}: ask cards horizontal overflow`)
        for (const [k, m] of [['single1', ask.single1], ['single2', ask.single2], ['sending', ask.sending]]) {
          assert.ok(m.height >= 44, `${tag} ${k}: height ${m.height} < 44`)
          assert.ok(m.fontSize >= 14, `${tag} ${k}: fontSize ${m.fontSize} shrunk below 14px`)
          assert.ok(m.keyDelta <= 1.0, `${tag} ${k}: key center delta ${m.keyDelta.toFixed(2)}px > 1px`)
          assert.ok(m.labelDelta <= 1.0, `${tag} ${k}: label center delta ${m.labelDelta.toFixed(2)}px > 1px`)
          assert.ok(m.keyLabelDelta <= 0.5, `${tag} ${k}: key vs label center delta ${m.keyLabelDelta.toFixed(2)}px > 0.5px`)
          assert.equal(m.overflowX, false, `${tag} ${k}: button overflowX`)
        }
        assert.ok(ask.sending.tagKeyDelta <= 1.0, `${tag} sending tag center delta ${ask.sending.tagKeyDelta.toFixed(2)}px > 1px`)
        assert.equal(ask.sending.tagOverlapLabel, false, `${tag}: sending tag overlaps label`)

        for (const [k, m] of [['descOpt', ask.descOpt], ['wrapOpt', ask.wrapOpt]]) {
          assert.ok(Math.abs(m.padTop - m.padBottom) <= 1.0, `${tag} ${k}: asymmetric padding top=${m.padTop} bottom=${m.padBottom}`)
          assert.ok(m.keyFirstLineDelta <= 1.5, `${tag} ${k}: key not aligned with first line (${m.keyFirstLineDelta.toFixed(2)}px)`)
          assert.equal(m.overflowX, false, `${tag} ${k}: overflowX`)
        }

        // Historical read-only card stays compact (single-line item < 36px, NOT 44px) and preserves its own borders
        assert.ok(ask.hist.opt2Height < 36, `${tag}: single-line historical opt should stay compact (got ${ask.hist.opt2Height}px)`)
        assert.equal(ask.hist.optsBorderTop, 0, `${tag}: historical ul.convo-ask-opts must not inherit top divider`)
        assert.equal(ask.hist.opt2BorderBottom, 1, `${tag}: historical last li.convo-ask-opt must keep bottom border`)

        if (vp.w === 390 || vp.w === 1440) {
          await saveShot(`ask-${vp.w}-${theme}.png`)
        }

        // (B) Issue #6: Split-Pane Picker
        if (vp.w <= 640) {
          await evalJson(`window.__renderSplitPicker(${JSON.stringify(theme)}, 'mobile')`)
          await evalJson(`(async () => { const b = document.getElementById('picker-box'); if (b && b.getAnimations) await Promise.all(b.getAnimations().map((a) => a.finished.catch(() => {}))); })()`)
          const mob = await waitGeometryStable(
            evalJson,
            `(() => { const b = document.getElementById('picker-box'); if (!b) return null; const r = b.getBoundingClientRect(); return { viewportW: window.innerWidth, viewportH: window.innerHeight, picker: { left: Math.round(r.left), top: Math.round(r.top), right: Math.round(r.right), bottom: Math.round(r.bottom), width: Math.round(r.width), height: Math.round(r.height) }, docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1 }; })()`,
            `${tag}-mobile-picker`,
          )
          assert.equal(mob.docOverflowX, false, `${tag}: mobile picker overflowX`)
          assert.ok(Math.abs(mob.picker.left) <= 1, `${tag}: mobile sheet left=${mob.picker.left}`)
          assert.ok(Math.abs(mob.picker.width - vp.w) <= 1, `${tag}: mobile sheet width=${mob.picker.width} != ${vp.w}`)
          assert.ok(Math.abs(mob.picker.bottom - vp.h) <= 1, `${tag}: mobile sheet bottom=${mob.picker.bottom} != ${vp.h}`)
          await saveShot(`picker-${vp.w}-${theme}.png`)
        } else {
          for (const mode of ['right-1tab', 'right-many', 'left-many', 'right-key']) {
            await evalJson(`window.__renderSplitPicker(${JSON.stringify(theme)}, ${JSON.stringify(mode)})`)
            await evalJson(`(async () => { const b = document.getElementById('picker-box'); if (b && b.getAnimations) await Promise.all(b.getAnimations().map((a) => a.finished.catch(() => {}))); })()`)
            const sp = await waitGeometryStable(
              evalJson,
              `(() => { const r = (id) => { const el = document.getElementById(id); if (!el) return null; const b = el.getBoundingClientRect(); return { left: Math.round(b.left), top: Math.round(b.top), right: Math.round(b.right), bottom: Math.round(b.bottom), width: Math.round(b.width), height: Math.round(b.height) }; }; const picker = r('picker-box'); if (!picker) return null; return { bounds: r('agent-groups'), leftBar: r('bar-left'), rightBar: r('bar-right'), picker, back: r('picker-back'), docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1 }; })()`,
              `${tag}-${mode}`,
            )
            const mtag = `${tag}-${mode}`
            assert.equal(sp.docOverflowX, false, `${mtag}: split picker overflowX`)
            assert.ok(sp.picker.left >= sp.bounds.left + 11, `${mtag}: picker left ${sp.picker.left} outside bounds ${sp.bounds.left}`)
            assert.ok(sp.picker.right <= sp.bounds.right - 11, `${mtag}: picker right ${sp.picker.right} overflows viewport ${sp.bounds.right}`)
            assert.ok(sp.picker.bottom <= sp.bounds.bottom - 7, `${mtag}: picker bottom ${sp.picker.bottom} overlaps status bar ${sp.bounds.bottom}`)
            assert.ok(sp.back.width >= vp.w - 1, `${mtag}: scrim must cover full split workspace, got ${sp.back.width}`)

            if (mode.startsWith('right')) {
              assert.ok(sp.picker.top >= sp.rightBar.bottom, `${mtag}: picker top ${sp.picker.top} overlaps right tab bar ${sp.rightBar.bottom}`)
              if (vp.w >= 1280) {
                assert.ok(sp.picker.left >= sp.rightBar.left + 11, `${mtag}: picker left ${sp.picker.left} escaped right pane ${sp.rightBar.left}`)
                assert.ok(sp.picker.right <= sp.rightBar.right - 11, `${mtag}: picker right ${sp.picker.right} escaped right pane ${sp.rightBar.right}`)
              } else {
                // 820px narrow split: right-aligned to right pane, center clearly inside right half
                const pickerCenterX = (sp.picker.left + sp.picker.right) / 2
                assert.ok(pickerCenterX > sp.rightBar.left, `${mtag}: narrow split right picker center ${pickerCenterX} should sit over right pane ${sp.rightBar.left}`)
                assert.ok(sp.picker.right >= sp.rightBar.right - 16, `${mtag}: narrow split right picker should right-align to right pane`)
              }
            } else {
              assert.ok(sp.picker.top >= sp.leftBar.bottom, `${mtag}: picker top ${sp.picker.top} overlaps left tab bar ${sp.leftBar.bottom}`)
              if (vp.w >= 1280) {
                assert.ok(sp.picker.right <= sp.leftBar.right - 11, `${mtag}: left picker spilled across split divider (${sp.picker.right} > ${sp.leftBar.right - 11})`)
              }
            }
            if (mode === 'right-1tab' && (vp.w === 820 || vp.w === 1280 || vp.w === 1440 || vp.w === 2560)) {
              await saveShot(`picker-right-${vp.w}-${theme}.png`)
            }
            // P2-2: Verify ResizeObserver reacts when split ratio changes (50% -> 30% -> 75%, outer container unchanged)
            if (mode === 'right-1tab' && vp.w === 1440 && theme === 'light') {
              const beforeLeft = sp.picker.left
              await evalJson(`window.__pickerRoFires = 0; window.__resizeSplitPct(30)`)
              const wider = await waitGeometryStable(
                evalJson,
                `(() => { const b = document.getElementById('picker-box'); const rb = document.getElementById('bar-right'); const ag = document.getElementById('agent-groups'); if (!b || !rb || !ag) return null; const pr = b.getBoundingClientRect(); const rr = rb.getBoundingClientRect(); const gr = ag.getBoundingClientRect(); return { roFires: window.__pickerRoFires, left: Math.round(pr.left), right: Math.round(pr.right), rightBarLeft: Math.round(rr.left), boundsRight: Math.round(gr.right) }; })()`,
                `${mtag}-split-30`,
              )
              assert.ok(wider.roFires > 0, 'ResizeObserver must fire when --split-pct changes from 50% to 30%')
              assert.ok(wider.left < beforeLeft, `picker left must follow right pane leftward on 50%->30% (${beforeLeft} -> ${wider.left})`)
              assert.ok(wider.left >= wider.rightBarLeft + 11 && wider.right <= wider.boundsRight - 11, `resized 30% picker must stay inside right pane`)

              await evalJson(`window.__pickerRoFires = 0; window.__resizeSplitPct(75)`)
              const narrower = await waitGeometryStable(
                evalJson,
                `(() => { const b = document.getElementById('picker-box'); const rb = document.getElementById('bar-right'); const ag = document.getElementById('agent-groups'); if (!b || !rb || !ag) return null; const pr = b.getBoundingClientRect(); const rr = rb.getBoundingClientRect(); const gr = ag.getBoundingClientRect(); return { roFires: window.__pickerRoFires, left: Math.round(pr.left), right: Math.round(pr.right), rightBarLeft: Math.round(rr.left), boundsRight: Math.round(gr.right) }; })()`,
                `${mtag}-split-75`,
              )
              assert.ok(narrower.roFires > 0, 'ResizeObserver must fire when --split-pct changes from 30% to 75%')
              assert.ok(narrower.left > wider.left, `picker left must shift rightward on 30%->75% (${wider.left} -> ${narrower.left})`)
              assert.ok(narrower.right <= narrower.boundsRight - 11, `resized 75% picker right ${narrower.right} must not overflow ${narrower.boundsRight}`)
            }
          }
        }
      }
    }
    console.log('notion-chatui: headless Chrome multi-viewport checks (390/820/1280/1440/2560 x light/dark) passed')
  } finally {
    try { ws?.close() } catch {}
    await stopProcessGroup(chrome)
    await closeHttpServer(server)
    rmSync(userDataDir, { recursive: true, force: true })
  }
}

runSourceAndUnitChecks()
const bin = findChromium()
if (!bin) {
  console.log('notion-chatui: skipping headless Chrome checks (no Chromium binary found)')
} else {
  await runBrowserChecks(bin)
}
