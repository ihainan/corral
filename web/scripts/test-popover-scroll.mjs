// Regression tests for popover / menu / hover-card scroll-dismissal rules:
// 1) Pure unit tests for shouldCloseOnScroll (document/ancestor vs unrelated/internal scroll).
// 2) Static source checks verifying every capture-phase scroll-to-close overlay uses shouldCloseOnScroll.
// 3) Real headless Chromium (Page.bringToFront + real Input.dispatchMouseEvent clicks) verifying:
//    - Focused input with long horizontally scrolled text -> real mouse click on ListboxSelect trigger
//      triggers input scrollLeft reset yet dropdown stays open >= 500ms.
//    - Same repro for ui.tsx Popover (Menu & MenuLayer at="point").
//    - PicChip hover tooltip stays open when unrelated containers scroll and closes when its ancestor scrolls.
//    - Scrolling inside the menu/listbox itself keeps it open.
//    - Background unrelated list scrollTop change keeps each overlay open.
//    - Ancestor container scroll closes each overlay.
//    - Outside click and Escape key still close ListboxSelect, Menu, and MenuLayer.

import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import { homedir } from 'node:os'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import react from '@vitejs/plugin-react'
import ts from 'typescript-api'
import { build as viteBuild } from 'vite'
import { testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const readSrc = (rel) => readFileSync(fileURLToPath(new URL(rel, import.meta.url)), 'utf8')

function removeTempDir(dir) {
  try {
    rmSync(dir, { recursive: true, force: true, maxRetries: 10, retryDelay: 200 })
  } catch (err) {
    console.warn(`warning: could not remove temp dir ${dir}: ${err.code || err.message}`)
  }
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
      // ignore unreadable cache
    }
  }
  return candidates.find((p) => existsSync(p))
}

function transpile(code) {
  return ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  }).outputText
}

// ============================================================================
// 1. Unit tests & source contract checks
// ============================================================================
const popoverScrollPath = join(webDir, 'src/components/popoverScroll.ts')
assert.ok(existsSync(popoverScrollPath), 'popoverScroll.ts must exist')
{
  const code = transpile(readFileSync(popoverScrollPath, 'utf8'))
  const mod = await import(`data:text/javascript;base64,${Buffer.from(code).toString('base64')}`)
  const { shouldCloseOnScroll } = mod
  assert.equal(typeof shouldCloseOnScroll, 'function', 'shouldCloseOnScroll must be exported')

  // Minimal DOM node tree mock for pure unit tests
  function mkNode(name, doc) {
    const node = {
      name,
      ownerDocument: doc,
      children: [],
      appendChild(child) {
        child.parentNode = this
        this.children.push(child)
        return child
      },
      contains(other) {
        if (!other) return false
        if (other === this) return true
        for (const c of this.children) {
          if (c.contains(other)) return true
        }
        return false
      },
    }
    return node
  }

  const fakeWin = { name: 'window' }
  const fakeDoc = {
    name: 'document',
    defaultView: fakeWin,
    documentElement: null,
    body: null,
    scrollingElement: null,
  }
  const htmlEl = mkNode('html', fakeDoc)
  const bodyEl = mkNode('body', fakeDoc)
  htmlEl.appendChild(bodyEl)
  fakeDoc.documentElement = htmlEl
  fakeDoc.body = bodyEl
  fakeDoc.scrollingElement = htmlEl

  const dialogScroll = mkNode('dialog-scroll', fakeDoc)
  const inputSibling = mkNode('dir-input', fakeDoc)
  const triggerBtn = mkNode('trigger-btn', fakeDoc)
  const triggerInner = mkNode('trigger-span', fakeDoc)
  triggerBtn.appendChild(triggerInner)
  dialogScroll.appendChild(inputSibling)
  dialogScroll.appendChild(triggerBtn)

  const sideList = mkNode('side-list', fakeDoc)
  const popoverEl = mkNode('popover', fakeDoc)
  const popoverList = mkNode('popover-list', fakeDoc)
  popoverEl.appendChild(popoverList)

  bodyEl.appendChild(dialogScroll)
  bodyEl.appendChild(sideList)
  bodyEl.appendChild(popoverEl)

  // Should CLOSE: document / window / scrollingElement / documentElement / body / strict ancestor of anchor
  assert.equal(shouldCloseOnScroll(fakeWin, triggerBtn, popoverEl), true, 'window scroll closes')
  assert.equal(shouldCloseOnScroll(fakeDoc, triggerBtn, popoverEl), true, 'document scroll closes')
  assert.equal(shouldCloseOnScroll(htmlEl, triggerBtn, popoverEl), true, 'documentElement/scrollingElement scroll closes')
  assert.equal(shouldCloseOnScroll(bodyEl, triggerBtn, popoverEl), true, 'body scroll closes')
  assert.equal(shouldCloseOnScroll(dialogScroll, triggerBtn, popoverEl), true, 'ancestor scroll closes')

  // Should NOT close: popover itself, child of popover, sibling input, unrelated side list, anchor itself, child of anchor, null
  assert.equal(shouldCloseOnScroll(popoverEl, triggerBtn, popoverEl), false, 'popover self scroll keeps open')
  assert.equal(shouldCloseOnScroll(popoverList, triggerBtn, popoverEl), false, 'popover descendant scroll keeps open')
  assert.equal(shouldCloseOnScroll(inputSibling, triggerBtn, popoverEl), false, 'sibling input scrollLeft reset keeps open')
  assert.equal(shouldCloseOnScroll(sideList, triggerBtn, popoverEl), false, 'unrelated sidebar list scroll keeps open')
  assert.equal(shouldCloseOnScroll(triggerBtn, triggerBtn, popoverEl), false, 'anchor self scroll keeps open')
  assert.equal(shouldCloseOnScroll(triggerInner, triggerBtn, popoverEl), false, 'anchor descendant scroll keeps open')
  assert.equal(shouldCloseOnScroll(null, triggerBtn, popoverEl), false, 'null target keeps open')
  assert.equal(shouldCloseOnScroll(sideList, null, popoverEl), false, 'unrelated scroll with null anchor keeps open')
  assert.equal(shouldCloseOnScroll(fakeDoc, null, popoverEl), true, 'document scroll with null anchor closes')

  // Static contract checks on all 3 fixed overlays
  const listboxSrc = readSrc('../src/components/ListboxSelect.tsx')
  const uiSrc = readSrc('../src/components/ui.tsx')
  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  assert.match(listboxSrc, /shouldCloseOnScroll\(e\.target,\s*triggerRef\.current\(\),\s*ref\.current\)/, 'ListboxPopover uses shouldCloseOnScroll')
  assert.match(uiSrc, /shouldCloseOnScroll\(e\.target,\s*triggerRef\.current\(\),\s*ref\.current\)/, 'ui.tsx Popover uses shouldCloseOnScroll')
  assert.match(convoSrc, /shouldCloseOnScroll\(e\.target,\s*btnRef\.current\)/, 'Conversation PicChip uses shouldCloseOnScroll')

  // Guard: audit every capture-phase window scroll listener in web/src/ so no new
  // overlay silently reintroduces an unconditional close-on-any-scroll bug.
  const srcRoot = join(webDir, 'src')
  const foundCaptureScroll = []
  const walk = (dir) => {
    for (const ent of readdirSync(dir, { withFileTypes: true })) {
      const full = join(dir, ent.name)
      if (ent.isDirectory()) walk(full)
      else if (/\.[tj]sx?$/.test(ent.name)) {
        const text = readFileSync(full, 'utf8')
        const lines = text.split('\n')
        for (let i = 0; i < lines.length; i++) {
          if (/window\.addEventListener\(\s*['"]scroll['"]/.test(lines[i]) && /,\s*true\s*\)|capture\s*:\s*true/.test(lines[i])) {
            foundCaptureScroll.push(`${full.slice(srcRoot.length + 1)}:${lines[i].trim()}`)
          }
        }
      }
    }
  }
  walk(srcRoot)
  const expectedFiles = [
    'components/ListboxSelect.tsx',
    'components/inPageAlertAnchor.ts',
    'components/ui.tsx',
    'terminal/Conversation.tsx',
  ]
  for (const hit of foundCaptureScroll) {
    const rel = hit.split(':')[0]
    assert.ok(expectedFiles.includes(rel), `Unaudited capture-phase window scroll listener found: ${hit}`)
  }
  assert.equal(foundCaptureScroll.length, 5, `Expected exactly 5 audited capture-phase window scroll listeners, got: ${JSON.stringify(foundCaptureScroll)}`)
}

// ============================================================================
// 2. Real headless Chromium regression checks (real mouse click + focus shift)
// ============================================================================
async function runBrowserChecks(bin) {
  const cacheBase = join(webDir, 'node_modules', '.cache', 'popover-scroll')
  mkdirSync(cacheBase, { recursive: true })
  const workDir = mkdtempSync(join(cacheBase, 'run-'))
  const outDir = join(workDir, 'dist')
  const profileDir = join(workDir, 'profile')
  const xdgConfig = join(workDir, 'xdg-config')
  const xdgCache = join(workDir, 'xdg-cache')
  mkdirSync(xdgConfig, { recursive: true })
  mkdirSync(xdgCache, { recursive: true })

  const convoSrc = readSrc('../src/terminal/Conversation.tsx')
  const hasPicChipExport = /export function PicChip\(/.test(convoSrc)

  const harnessTsx = `
import React, { useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import './src/styles/app.css'
import './src/styles/terminal.css'
import { ListboxSelect } from './src/components/ListboxSelect'
import { Menu, MenuLayer } from './src/components/ui'
${hasPicChipExport ? `import { PicChip } from './src/terminal/Conversation'` : ''}

const LONG_PATH = '/home/ihainan/shared/projects/corral-very-long-workspace-directory-name/packages/web/src/components/deeply/nested/path/for/scroll-reset-repro'

const OPTIONS = Array.from({ length: 16 }, (_, i) => ({
  value: 'sess-' + i,
  text: 'Session ' + i + ' · herdr',
}))

const MENU_ITEMS = Array.from({ length: 14 }, (_, i) => ({
  label: 'Menu action ' + i,
  onSelect: () => {},
}))

const FAKE_THUMB = () =>
  Promise.resolve(
    new Blob(
      ['<svg xmlns="http://www.w3.org/2000/svg" width="120" height="80"><rect width="120" height="80" fill="#2563eb"/></svg>'],
      { type: 'image/svg+xml' },
    ),
  )

function App() {
  const [dir, setDir] = useState(LONG_PATH)
  const [val, setVal] = useState('sess-0')
  const [ctxAnchor, setCtxAnchor] = useState<DOMRect | null>(null)
  const ctxRowRef = useRef<HTMLButtonElement>(null)

  return (
    <div style={{ display: 'flex', gap: 16, padding: 16, height: '100vh', boxSizing: 'border-box', overflow: 'hidden' }}>
      {/* Unrelated background scroll container (simulates sidebar or conversation auto-scroll) */}
      <div
        id="bg-scroller"
        style={{ width: 220, height: 320, overflowY: 'auto', border: '1px solid #999', padding: 8, flexShrink: 0 }}
      >
        <div style={{ height: 900 }}>Background list content</div>
      </div>

      {/* Scrollable dialog / ancestor container for ListboxSelect + Menu */}
      <div
        id="ancestor-scroller"
        style={{ width: 420, height: 420, overflowY: 'auto', border: '1px solid #999', padding: 16, flexShrink: 0 }}
      >
        <div style={{ height: 1000, display: 'flex', flexDirection: 'column', gap: 14 }}>
          <label className="field">
            <span>Directory</span>
            <input
              id="long-dir-input"
              className="input"
              type="text"
              value={dir}
              onChange={(e) => setDir(e.target.value)}
              style={{ width: 260 }}
            />
          </label>

          <div className="field" style={{ width: 260 }}>
            <span id="lb-label">Session</span>
            <ListboxSelect
              id="lb-trigger"
              label="Session"
              labelledBy="lb-label"
              value={val}
              options={OPTIONS}
              onChange={setVal}
            />
          </div>

          <div style={{ display: 'flex', gap: 12, alignItems: 'center' }}>
            <Menu
              label="Test dropdown menu"
              button={(open, toggle) => (
                <button
                  id="menu-trigger"
                  type="button"
                  className="btn"
                  aria-expanded={open}
                  onClick={toggle}
                >
                  Open menu
                </button>
              )}
              items={() => MENU_ITEMS}
            />

            <button
              ref={ctxRowRef}
              id="ctx-trigger"
              type="button"
              className="btn"
              onClick={(e) => {
                const r = e.currentTarget.getBoundingClientRect()
                setCtxAnchor(new DOMRect(r.left + 8, r.bottom + 2, 0, 0))
              }}
            >
              Open point menu
            </button>
            {ctxAnchor && (
              <MenuLayer
                label="Point context menu"
                anchor={ctxAnchor}
                at="point"
                sheet={false}
                trigger={() => ctxRowRef.current}
                items={MENU_ITEMS}
                onClose={() => setCtxAnchor(null)}
              />
            )}
          </div>
        </div>
      </div>

      {/* Scrollable conversation pane hosting PicChip */}
      <div
        id="pic-ancestor"
        style={{ width: 320, height: 320, overflowY: 'auto', border: '1px solid #999', padding: 16, position: 'relative', flexShrink: 0 }}
      >
        <div style={{ height: 900, paddingTop: 40, flexShrink: 0 }}>
          ${hasPicChipExport ? `<PicChip path="/tmp/demo-screenshot.png" said="demo-screenshot.png" thumb={FAKE_THUMB} onOpen={() => {}} />` : '<span id="no-picchip" />'}
        </div>
      </div>
    </div>
  )
}

createRoot(document.getElementById('root')!).render(<App />)
`
  const virtualEntry = join(webDir, '__popover_scroll_harness__.tsx')

  await viteBuild({
    root: webDir,
    configFile: false,
    logLevel: 'silent',
    plugins: [
      {
        name: 'virtual-harness',
        enforce: 'pre',
        resolveId(id) {
          if (id === virtualEntry) return virtualEntry
          if (id === 'virtual:speech-worklet-url') return '\0virtual:speech-worklet-url'
        },
        load(id) {
          if (id === virtualEntry) return harnessTsx
          if (id === '\0virtual:speech-worklet-url') return 'export default ""'
        },
      },
      react(),
    ],
    build: {
      outDir,
      emptyOutDir: true,
      minify: false,
      cssCodeSplit: false,
      rolldownOptions: {
        input: virtualEntry,
        output: {
          entryFileNames: 'harness.js',
          assetFileNames: (info) => (info.names?.[0]?.endsWith('.css') ? 'harness.css' : 'assets/[name][extname]'),
        },
      },
    },
  })
  writeFileSync(
    join(outDir, 'index.html'),
    '<!doctype html><html><head><meta charset="utf-8" /><link rel="stylesheet" href="/harness.css" /></head><body><div id="root"></div><script type="module" src="/harness.js"></script></body></html>',
  )

  const mime = { '.html': 'text/html', '.js': 'application/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' }
  const server = http.createServer((req, res) => {
    const urlPath = (req.url || '/').split('?')[0]
    const filePath = join(outDir, urlPath === '/' ? 'index.html' : urlPath)
    if (!existsSync(filePath)) {
      res.writeHead(404)
      res.end('not found')
      return
    }
    res.writeHead(200, { 'Content-Type': mime[extname(filePath)] || 'application/octet-stream' })
    res.end(readFileSync(filePath))
  })
  await new Promise((r) => server.listen(0, '127.0.0.1', r))
  const { port } = server.address()

  const chrome = spawn(
    bin,
    [
      '--headless=new',
      '--disable-gpu',
      '--no-sandbox',
      '--disable-dev-shm-usage',
      ...testBrowserFlags,
      '--remote-debugging-port=0',
      `--user-data-dir=${profileDir}`,
      '--window-size=1440,900',
      'about:blank',
    ],
    { stdio: ['ignore', 'ignore', 'pipe'], env: { ...process.env, XDG_CONFIG_HOME: xdgConfig, XDG_CACHE_HOME: xdgCache } },
  )

  let ws
  try {
    let debugPort = 0
    await new Promise((resolvePort, rejectPort) => {
      let buf = ''
      const timer = setTimeout(() => rejectPort(new Error('Chromium startup timeout')), 60000)
      chrome.stderr.on('data', (chunk) => {
        buf += chunk.toString()
        const m = buf.match(/DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)/)
        if (m) {
          clearTimeout(timer)
          debugPort = Number(m[1])
          resolvePort()
        }
      })
      chrome.on('exit', (code) => {
        clearTimeout(timer)
        rejectPort(new Error(`Chromium exited early (${code}): ${buf}`))
      })
    })

    const target = await waitPageTarget(debugPort)
    ws = new WebSocket(target.webSocketDebuggerUrl)
    await new Promise((res, rej) => {
      ws.addEventListener('open', res, { once: true })
      ws.addEventListener('error', rej, { once: true })
    })

    let nextId = 1
    const pending = new Map()
    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(String(ev.data))
      if (msg.id && pending.has(msg.id)) {
        const { resolve: res, reject: rej } = pending.get(msg.id)
        pending.delete(msg.id)
        if (msg.error) rej(new Error(msg.error.message))
        else res(msg.result)
      }
    })
    const cdp = (method, params = {}) =>
      new Promise((res, rej) => {
        const id = nextId++
        pending.set(id, { resolve: res, reject: rej })
        ws.send(JSON.stringify({ id, method, params }))
      })

    const evalJson = async (expression) => {
      const r = await cdp('Runtime.evaluate', { expression, returnByValue: true, awaitPromise: true })
      if (r.exceptionDetails) {
        throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text)
      }
      return r.result?.value
    }

    const waitFor = async (expr, label, timeoutMs = 4000) => {
      const deadline = Date.now() + timeoutMs
      while (Date.now() < deadline) {
        if (await evalJson(`Boolean(${expr})`)) return
        await new Promise((r) => setTimeout(r, 30))
      }
      throw new Error(`Timed out waiting for: ${label}`)
    }

    const realMouseClick = async (selector) => {
      const pt = await evalJson(`(() => {
        const el = document.querySelector(${JSON.stringify(selector)});
        if (!el) return null;
        const r = el.getBoundingClientRect();
        return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
      })()`)
      assert.ok(pt, `element not found for real mouse click: ${selector}`)
      await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x: pt.x, y: pt.y })
      await Promise.all([
        cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x: pt.x, y: pt.y, button: 'left', clickCount: 1 }),
        cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x: pt.x, y: pt.y, button: 'left', clickCount: 1 }),
      ])
    }

    const realMouseClickAt = async (x, y) => {
      await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x, y })
      await cdp('Input.dispatchMouseEvent', { type: 'mousePressed', x, y, button: 'left', clickCount: 1 })
      await cdp('Input.dispatchMouseEvent', { type: 'mouseReleased', x, y, button: 'left', clickCount: 1 })
    }

    const pressEsc = async () => {
      await cdp('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
      await cdp('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 })
    }

    // Focus the long input and scroll it horizontally to the far right (so blur resets scrollLeft -> 0 and fires scroll!)
    const focusAndScrollLongInput = async () => {
      await cdp('Page.bringToFront')
      const state = await evalJson(`(async () => {
        const inp = document.getElementById('long-dir-input');
        inp.focus();
        inp.setSelectionRange(inp.value.length, inp.value.length);
        inp.scrollLeft = inp.scrollWidth;
        // Flush any scroll event caused by programmatically setting scrollLeft before clicking
        await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
        window.__inputScrollCount = 0;
        if (!window.__inputScrollListenerAdded) {
          window.addEventListener('scroll', (e) => { if (e.target === inp) window.__inputScrollCount++; }, true);
          window.__inputScrollListenerAdded = true;
        }
        return {
          focused: document.activeElement === inp,
          hasFocus: document.hasFocus(),
          scrollLeft: inp.scrollLeft,
          scrollWidth: inp.scrollWidth,
          clientWidth: inp.clientWidth,
        };
      })()`)
      assert.equal(state.hasFocus, true, 'page must have focus after Page.bringToFront')
      assert.equal(state.focused, true, 'long-dir-input must be focused')
      assert.ok(state.scrollLeft > 20, `long-dir-input must be horizontally scrolled (scrollLeft=${state.scrollLeft}, scrollWidth=${state.scrollWidth}, clientWidth=${state.clientWidth})`)
    }

    const setViewport = async (width, height, mobile) => {
      await cdp('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor: 1, mobile })
      await waitViewportReady(evalJson, width, height, { mobile })
    }

    await cdp('Page.enable')
    // bringToFront returns before a busy browser has given the page focus.
    await cdp('Emulation.setFocusEmulationEnabled', { enabled: true })
    await cdp('Runtime.enable')
    await setViewport(1440, 900, false)
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await waitFor(`document.getElementById('lb-trigger')`, 'harness mounted')
    await waitViewportReady(evalJson, 1440, 900, { mobile: false })
    await cdp('Page.bringToFront')

    // ---- Test 1: ListboxSelect ----
    await focusAndScrollLongInput()
    await realMouseClick('#lb-trigger')
    await new Promise((r) => setTimeout(r, 550))
    const lbAfterInputReset = await evalJson(`({
      open: Boolean(document.querySelector('.listbox-select-pop')),
      expanded: document.getElementById('lb-trigger')?.getAttribute('aria-expanded'),
      inputScrollCount: window.__inputScrollCount,
      inputScrollLeft: document.getElementById('long-dir-input')?.scrollLeft,
    })`)
    assert.ok(lbAfterInputReset.inputScrollCount >= 1, `repro check: input blur must have fired scroll event (got ${JSON.stringify(lbAfterInputReset)})`)
    assert.equal(lbAfterInputReset.open, true, `ListboxSelect must remain open >= 500ms after focused input scrollLeft reset (${JSON.stringify(lbAfterInputReset)})`)
    assert.equal(lbAfterInputReset.expanded, 'true', 'ListboxSelect trigger aria-expanded stays true')

    // Scrolling inside .listbox-select-pop itself does not close
    await evalJson(`(() => { const p = document.querySelector('.listbox-select-pop'); p.scrollTop = 60; })()`)
    await new Promise((r) => setTimeout(r, 80))
    assert.equal(await evalJson(`Boolean(document.querySelector('.listbox-select-pop'))`), true, 'ListboxSelect stays open on internal scroll')

    // Unrelated background container scrollTop change does not close
    await evalJson(`(() => { document.getElementById('bg-scroller').scrollTop = 180; })()`)
    await new Promise((r) => setTimeout(r, 80))
    assert.equal(await evalJson(`Boolean(document.querySelector('.listbox-select-pop'))`), true, 'ListboxSelect stays open on background list scroll')

    // Ancestor container scroll DOES close
    await evalJson(`(() => { document.getElementById('ancestor-scroller').scrollTop = 80; })()`)
    await waitFor(`!document.querySelector('.listbox-select-pop')`, 'ListboxSelect closes on ancestor scroll')
    await evalJson(`(() => { document.getElementById('ancestor-scroller').scrollTop = 0; })()`)

    // Outside click closes
    await realMouseClick('#lb-trigger')
    await waitFor(`document.querySelector('.listbox-select-pop')`, 'ListboxSelect reopened for outside click')
    await realMouseClickAt(10, 10)
    await waitFor(`!document.querySelector('.listbox-select-pop')`, 'ListboxSelect closes on outside click')

    // Escape closes
    await realMouseClick('#lb-trigger')
    await waitFor(`document.querySelector('.listbox-select-pop')`, 'ListboxSelect reopened for Esc')
    await pressEsc()
    await waitFor(`!document.querySelector('.listbox-select-pop')`, 'ListboxSelect closes on Escape')

    // ---- Test 2: ui.tsx Popover via <Menu> ----
    await focusAndScrollLongInput()
    await realMouseClick('#menu-trigger')
    await new Promise((r) => setTimeout(r, 550))
    const menuAfterReset = await evalJson(`({
      open: Boolean(document.querySelector('.menu[role="menu"]')),
      inputScrollCount: window.__inputScrollCount,
    })`)
    assert.ok(menuAfterReset.inputScrollCount >= 1, `repro check: input blur fired scroll before Menu (${JSON.stringify(menuAfterReset)})`)
    assert.equal(menuAfterReset.open, true, `Menu Popover must remain open >= 500ms after focused input scrollLeft reset (${JSON.stringify(menuAfterReset)})`)

    // Scrolling inside .menu itself does not close Menu
    await evalJson(`(() => { const m = document.querySelector('.menu[role="menu"]'); m.style.maxHeight = '160px'; m.scrollTop = 40; })()`)
    await new Promise((r) => setTimeout(r, 80))
    assert.equal(await evalJson(`Boolean(document.querySelector('.menu[role="menu"]'))`), true, 'Menu Popover stays open on internal scroll')

    // Unrelated background scroll does not close Menu
    await evalJson(`(() => { document.getElementById('bg-scroller').scrollTop = 320; })()`)
    await new Promise((r) => setTimeout(r, 80))
    assert.equal(await evalJson(`Boolean(document.querySelector('.menu[role="menu"]'))`), true, 'Menu Popover stays open on background list scroll')

    // Ancestor scroll closes Menu
    await evalJson(`(() => { document.getElementById('ancestor-scroller').scrollTop = 90; })()`)
    await waitFor(`!document.querySelector('.menu[role="menu"]')`, 'Menu Popover closes on ancestor scroll')
    await evalJson(`(() => { document.getElementById('ancestor-scroller').scrollTop = 0; })()`)

    // Outside click & Esc close Menu
    await realMouseClick('#menu-trigger')
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'Menu reopened for outside click')
    await realMouseClickAt(10, 10)
    await waitFor(`!document.querySelector('.menu[role="menu"]')`, 'Menu closes on outside click')

    await realMouseClick('#menu-trigger')
    await waitFor(`document.querySelector('.menu[role="menu"]')`, 'Menu reopened for Esc')
    await pressEsc()
    await waitFor(`!document.querySelector('.menu[role="menu"]')`, 'Menu closes on Escape')

    // ---- Test 3: ui.tsx Popover via <MenuLayer at="point"> (context menu) ----
    await focusAndScrollLongInput()
    await realMouseClick('#ctx-trigger')
    await new Promise((r) => setTimeout(r, 550))
    assert.equal(
      await evalJson(`Boolean(document.querySelector('.menu[role="menu"]'))`),
      true,
      'MenuLayer(at=point) must remain open >= 500ms after focused input scrollLeft reset',
    )
    await evalJson(`(() => { document.getElementById('bg-scroller').scrollTop = 440; })()`)
    await new Promise((r) => setTimeout(r, 80))
    assert.equal(await evalJson(`Boolean(document.querySelector('.menu[role="menu"]'))`), true, 'MenuLayer(at=point) stays open on background scroll')
    await evalJson(`(() => { document.getElementById('ancestor-scroller').scrollTop = 70; })()`)
    await waitFor(`!document.querySelector('.menu[role="menu"]')`, 'MenuLayer(at=point) closes on ancestor scroll')
    await evalJson(`(() => { document.getElementById('ancestor-scroller').scrollTop = 0; })()`)

    // ---- Test 4: Conversation.tsx PicChip hover thumbnail popover ----
    assert.equal(hasPicChipExport, true, 'Conversation.tsx must export PicChip for regression coverage')
    {
      const picPt = await evalJson(`(() => {
        const el = document.querySelector('#pic-ancestor .convo-pic');
        const r = el.getBoundingClientRect();
        return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
      })()`)
      await cdp('Input.dispatchMouseEvent', { type: 'mouseMoved', x: picPt.x, y: picPt.y })
      await waitFor(`document.querySelector('.convo-pic-hover')`, 'PicChip hover popover opened')

      // Unrelated container scroll must NOT close PicChip hover popover
      await evalJson(`(() => { document.getElementById('bg-scroller').scrollTop = 100; document.getElementById('ancestor-scroller').scrollTop = 60; })()`)
      await new Promise((r) => setTimeout(r, 120))
      assert.equal(await evalJson(`Boolean(document.querySelector('.convo-pic-hover'))`), true, 'PicChip hover popover stays open when unrelated containers scroll')

      // Ancestor scroll (#pic-ancestor) MUST close PicChip hover popover
      const picScrollTop = await evalJson(`(() => { const el = document.getElementById('pic-ancestor'); el.scrollTop = 80; return el.scrollTop; })()`)
      assert.ok(picScrollTop > 0, `pic-ancestor must actually scroll (scrollTop=${picScrollTop})`)
      await waitFor(`!document.querySelector('.convo-pic-hover')`, 'PicChip hover popover closes when its ancestor scrolls')
    }
  } finally {
    try { ws?.close() } catch {}
    try { chrome.kill('SIGKILL') } catch {}
    await new Promise((r) => server.close(r))
    removeTempDir(workDir)
  }
}

const chromeBin = findChromium()
if (chromeBin && typeof WebSocket === 'function') {
  await runBrowserChecks(chromeBin)
  console.log('popover-scroll: unit + real Chromium regression tests passed')
} else {
  console.log('popover-scroll: unit tests passed (browser checks skipped: Chromium/WebSocket unavailable)')
}
