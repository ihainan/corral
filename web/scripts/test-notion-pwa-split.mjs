import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs'
import { spawn } from 'node:child_process'
import http from 'node:http'
import net from 'node:net'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import ts from 'typescript-api'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')
const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
const convoSrc = readFileSync(join(webDir, 'src/terminal/Conversation.tsx'), 'utf8')
const linkPolicySrc = readFileSync(join(webDir, 'src/linkPolicy.ts'), 'utf8')
const appLinkSrc = readFileSync(join(webDir, 'src/components/AppLink.tsx'), 'utf8')
const portsDialogSrc = readFileSync(join(webDir, 'src/terminal/PortsDialog.tsx'), 'utf8')

const BASE = 'https://corral.example.com/agents?s=abc'

function transpileEsm(src, jsx = false) {
  return ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      ...(jsx ? { jsx: ts.JsxEmit.ReactJSX } : {}),
    },
  }).outputText
}

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

async function runUnitAndBehavioralChecks() {
  // 1. Source invariants for Notion #12 (Conversation.tsx) and Notion #10 (PortsDialog.tsx)
  assert.match(convoSrc, /const \[wbW, setWbW\] = useState\(0\)/, 'Conversation.tsx must track wbW state')
  assert.match(
    convoSrc,
    /const canTermView = !!dockTerminal\?\.can && !!viewOf && !!convo\.of && \(wbW \|\| viewW\) >= TERM_VIEW_MIN/,
    'canTermView must use (wbW || viewW) >= TERM_VIEW_MIN',
  )
  assert.match(
    convoSrc,
    /const wbBox = el\.closest\('\.wb-agent-layout'\) \?\? box/,
    'Conversation.tsx ResizeObserver must resolve wbBox from .wb-agent-layout',
  )
  assert.match(convoSrc, /setWbW\(wbBox\.clientWidth\)/, 'Conversation.tsx ResizeObserver must update wbW')
  assert.match(
    convoSrc,
    /if \(wbBox !== box && wbBox !== el\) ro\.observe\(wbBox\)/,
    'Conversation.tsx ResizeObserver must observe wbBox when distinct from box/el',
  )
  assert.match(
    portsDialogSrc,
    /isIosStandaloneSafariBreakoutSupported\(getStandaloneNavEnv\(\)\)/,
    'PortsDialog.tsx openForward must check iOS standalone Safari breakout support',
  )

  // 2. Compile linkPolicy.ts and run exhaustive unit tests for iosStandaloneSafariBreakoutUrl
  const linkPolicyJs = transpileEsm(linkPolicySrc)
  const linkPolicyUrl = toDataUrl(linkPolicyJs)
  const { isIosStandaloneSafariBreakoutSupported, iosStandaloneSafariBreakoutUrl } = await import(linkPolicyUrl)

  const ios17Phone = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148',
    maxTouchPoints: 5,
  }
  const ios18Phone = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148',
    maxTouchPoints: 5,
  }
  const ipadDesktopNoVer = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148',
    maxTouchPoints: 5,
  }
  const ipadDesktop18 = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15',
    maxTouchPoints: 5,
  }
  const ipadDesktop16 = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/16.6 Safari/605.1.15',
    maxTouchPoints: 5,
  }
  const ipadClassic17 = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (iPad; CPU OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148',
    maxTouchPoints: 5,
  }
  const ios16Phone = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 16_7 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148',
    maxTouchPoints: 5,
  }
  const regularMobileSafari = {
    standalone: false,
    userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Mobile/15E148 Safari/604.1',
    maxTouchPoints: 5,
  }
  const macDesktop = {
    standalone: false,
    userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15',
    maxTouchPoints: 0,
  }
  const macStandaloneZeroTouch = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15',
    maxTouchPoints: 0,
  }
  const androidPwa = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36',
    maxTouchPoints: 5,
  }
  const iphoneMissingOs = {
    standalone: true,
    userAgent: 'Mozilla/5.0 (iPhone; CPU like Mac OS X) AppleWebKit/605.1.15',
    maxTouchPoints: 5,
  }

  // Supported env detection
  assert.equal(isIosStandaloneSafariBreakoutSupported(ios17Phone), true)
  assert.equal(isIosStandaloneSafariBreakoutSupported(ios18Phone), true)
  assert.equal(isIosStandaloneSafariBreakoutSupported(ipadDesktopNoVer), true)
  assert.equal(isIosStandaloneSafariBreakoutSupported(ipadDesktop18), true)
  assert.equal(isIosStandaloneSafariBreakoutSupported(ipadClassic17), true)
  assert.equal(isIosStandaloneSafariBreakoutSupported(ipadDesktop16), false)
  assert.equal(isIosStandaloneSafariBreakoutSupported(ios16Phone), false)
  assert.equal(isIosStandaloneSafariBreakoutSupported(iphoneMissingOs), false)
  assert.equal(isIosStandaloneSafariBreakoutSupported(regularMobileSafari), false)
  assert.equal(isIosStandaloneSafariBreakoutSupported(macDesktop), false)
  assert.equal(isIosStandaloneSafariBreakoutSupported(macStandaloneZeroTouch), false)
  assert.equal(isIosStandaloneSafariBreakoutSupported(androidPwa), false)
  assert.equal(isIosStandaloneSafariBreakoutSupported(undefined), false)

  // Cross-origin https & http on iOS 17.4 / 18.2 / iPadOS desktop-class UA
  for (const env of [ios17Phone, ios18Phone, ipadDesktopNoVer, ipadDesktop18, ipadClassic17]) {
    assert.equal(
      iosStandaloneSafariBreakoutUrl('https://github.com/org/repo', BASE, false, env),
      'x-safari-https://github.com/org/repo',
    )
    assert.equal(
      iosStandaloneSafariBreakoutUrl('http://10.0.0.5:8080/app?x=1#h', BASE, false, env),
      'x-safari-http://10.0.0.5:8080/app?x=1#h',
    )
    // Same-origin SPA route without forceNewTab stays in-app
    assert.equal(iosStandaloneSafariBreakoutUrl('/agents', BASE, false, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('https://corral.example.com/agents?s=1', BASE, false, env), null)
    // Same-origin non-SPA without forceNewTab does not break out; with forceNewTab=true breaks out
    assert.equal(iosStandaloneSafariBreakoutUrl('/fwd/123/', BASE, false, env), null)
    assert.equal(
      iosStandaloneSafariBreakoutUrl('/fwd/123/', BASE, true, env),
      'x-safari-https://corral.example.com/fwd/123/',
    )
    assert.equal(
      iosStandaloneSafariBreakoutUrl('/fwd/123/?return=%2F#view', BASE, true, env),
      'x-safari-https://corral.example.com/fwd/123/?return=%2F#view',
    )
    // mailto:, #section, javascript: never break out
    assert.equal(iosStandaloneSafariBreakoutUrl('mailto:ops@example.com', BASE, false, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('mailto:ops@example.com', BASE, true, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('#section', BASE, false, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('#section', BASE, true, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('javascript:alert(1)', BASE, false, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('javascript:alert(1)', BASE, true, env), null)
  }

  // Unsupported environments always return null
  for (const env of [ios16Phone, ipadDesktop16, regularMobileSafari, macDesktop, macStandaloneZeroTouch, androidPwa]) {
    assert.equal(iosStandaloneSafariBreakoutUrl('https://github.com/org/repo', BASE, false, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('https://github.com/org/repo', BASE, true, env), null)
    assert.equal(iosStandaloneSafariBreakoutUrl('/fwd/123/', BASE, true, env), null)
  }

  // 3. Behavioral tests for AppLink, openInNewTab, openTerminalLink, and openForward
  const React = (await import('react')).default
  const { renderToStaticMarkup } = await import('react-dom/server')
  globalThis.__TEST_PWA_REACT__ = React

  const navigated = []
  globalThis.__TEST_PWA_NAV__ = (p) => navigated.push(p)

  const routerStubUrl = toDataUrl('export function navigate(p) { globalThis.__TEST_PWA_NAV__(p) }')
  const jsxRuntimeStubUrl = toDataUrl(`
    const React = globalThis.__TEST_PWA_REACT__
    export function jsx(type, props, key) { return React.createElement(type, key !== undefined ? { ...props, key } : props) }
    export const jsxs = jsx
    export const Fragment = React.Fragment
  `)

  const appLinkJs = transpileEsm(appLinkSrc, true)
    .replaceAll('"react/jsx-runtime"', `"${jsxRuntimeStubUrl}"`)
    .replaceAll("'react/jsx-runtime'", `'${jsxRuntimeStubUrl}'`)
    .replaceAll("'../linkPolicy'", `'${linkPolicyUrl}'`)
    .replaceAll('"../linkPolicy"', `"${linkPolicyUrl}"`)
    .replaceAll("'../router'", `'${routerStubUrl}'`)
    .replaceAll('"../router"', `"${routerStubUrl}"`)
  const appLinkUrl = toDataUrl(appLinkJs)
  const { AppLink, openInNewTab, openTerminalLink } = await import(appLinkUrl)

  const assigned = []
  const opened = []
  const setBrowserEnv = (navEnv) => {
    assigned.length = 0
    opened.length = 0
    navigated.length = 0
    globalThis.window = {
      location: {
        href: BASE,
        assign: (u) => assigned.push(u),
      },
      navigator: navEnv,
      open: (url, target, features) => {
        const win = { opener: 'self', location: { href: url }, closed: false, close() { this.closed = true } }
        opened.push({ url, target, features, win })
        return win
      },
    }
  }

  const makeClickEvent = (overrides = {}) => {
    const ev = {
      button: 0,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true
      },
      ...overrides,
    }
    return ev
  }

  // (a) AppLink DOM markup stays clean https:// while click breaks out to x-safari-https:// in iOS 18 standalone
  setBrowserEnv(ios18Phone)
  const renderedHtml = renderToStaticMarkup(
    React.createElement(AppLink, { href: 'https://github.com/org/repo' }, 'GitHub'),
  )
  assert.ok(renderedHtml.includes('href="https://github.com/org/repo"'), `DOM href must stay clean https://, got: ${renderedHtml}`)
  assert.ok(!renderedHtml.includes('x-safari-'), `DOM href must NEVER contain x-safari-, got: ${renderedHtml}`)
  assert.ok(renderedHtml.includes('target="_blank"'), `expected target="_blank": ${renderedHtml}`)
  assert.ok(renderedHtml.includes('rel="noopener noreferrer"'), `expected rel="noopener noreferrer": ${renderedHtml}`)

  const extEl = AppLink({ href: 'https://github.com/org/repo', children: 'GitHub' })
  assert.equal(extEl.props.href, 'https://github.com/org/repo')
  const click1 = makeClickEvent()
  extEl.props.onClick(click1)
  assert.equal(click1.defaultPrevented, true, 'plain click in iOS 18 standalone must call preventDefault()')
  assert.deepEqual(assigned, ['x-safari-https://github.com/org/repo'])
  assert.deepEqual(opened, [])

  // Modifier click (Cmd+click) must not be hijacked
  setBrowserEnv(ios18Phone)
  const clickCmd = makeClickEvent({ metaKey: true })
  AppLink({ href: 'https://github.com/org/repo', children: 'GitHub' }).props.onClick(clickCmd)
  assert.equal(clickCmd.defaultPrevented, false)
  assert.deepEqual(assigned, [])

  // Same-origin SPA route stays in-app via navigate(), never breaks out
  setBrowserEnv(ios18Phone)
  const clickSpa = makeClickEvent()
  AppLink({ href: '/agents', children: 'Agents' }).props.onClick(clickSpa)
  assert.equal(clickSpa.defaultPrevented, true)
  assert.deepEqual(navigated, ['/agents'])
  assert.deepEqual(assigned, [])

  // native={true} must not break out
  setBrowserEnv(ios18Phone)
  const clickNative = makeClickEvent()
  AppLink({ href: 'https://github.com/org/repo', native: true, children: 'Native' }).props.onClick(clickNative)
  assert.equal(clickNative.defaultPrevented, false)
  assert.deepEqual(assigned, [])

  // Regular Mobile Safari (standalone: false) keeps native target="_blank" without preventDefault
  setBrowserEnv(regularMobileSafari)
  const clickRegular = makeClickEvent()
  AppLink({ href: 'https://github.com/org/repo', children: 'GitHub' }).props.onClick(clickRegular)
  assert.equal(clickRegular.defaultPrevented, false)
  assert.deepEqual(assigned, [])

  // (b) openInNewTab
  setBrowserEnv(ios18Phone)
  assert.equal(openInNewTab('https://github.com/org/repo'), null)
  assert.deepEqual(assigned, ['x-safari-https://github.com/org/repo'])
  assert.deepEqual(opened, [])

  setBrowserEnv(ios18Phone)
  assert.equal(openInNewTab('/fwd/123/?return=%2F'), null)
  assert.deepEqual(assigned, ['x-safari-https://corral.example.com/fwd/123/?return=%2F'])
  assert.deepEqual(opened, [])

  setBrowserEnv(macDesktop)
  const wDesktop = openInNewTab('https://github.com/org/repo')
  assert.ok(wDesktop)
  assert.deepEqual(assigned, [])
  assert.equal(opened.length, 1)
  assert.equal(opened[0].url, 'https://github.com/org/repo')

  // (c) openTerminalLink
  setBrowserEnv(ios18Phone)
  openTerminalLink('https://github.com/org/repo', makeClickEvent())
  assert.deepEqual(assigned, ['x-safari-https://github.com/org/repo'])
  assert.deepEqual(opened, [])
  assert.deepEqual(navigated, [])

  setBrowserEnv(ios18Phone)
  openTerminalLink('https://corral.example.com/agents?s=xyz', makeClickEvent())
  assert.deepEqual(navigated, ['/agents?s=xyz'])
  assert.deepEqual(assigned, [])
  assert.deepEqual(opened, [])

  setBrowserEnv(ios18Phone)
  openTerminalLink('https://github.com/org/repo', makeClickEvent({ metaKey: true }))
  assert.deepEqual(assigned, [])
  assert.equal(opened.length, 1)

  // (d) PortsDialog openForward
  const apiCalls = []
  globalThis.__TEST_PWA_API__ = async (method, path, body) => {
    apiCalls.push({ method, path, body })
    return { id: 'f1', host_id: body.host_id, port: body.port, url: '/fwd/tok123/', sharing: 'private' }
  }
  const reactStubUrl = toDataUrl('export const useEffect = () => {}; export const useRef = () => ({}); export const useState = () => [null, () => {}];')
  const lucideStubUrl = toDataUrl('export const ExternalLink = () => null; export const Globe = () => null; export const RotateCw = () => null; export const Trash2 = () => null;')
  const apiStubUrl = toDataUrl('export class ApiError extends Error {}; export const errorText = (e) => String(e); export const api = (...a) => globalThis.__TEST_PWA_API__(...a);')
  const i18nStubUrl = toDataUrl('export const t = (k) => k;')
  const uiStubUrl = toDataUrl('export const Confirm = () => null; export const Dialog = () => null; export const LoadError = () => null; export const useToast = () => () => {};')
  const pageTextStubUrl = toDataUrl('export const needsPortShareConfirm = () => false;')

  const portsJs = transpileEsm(portsDialogSrc, true)
    .replaceAll('"react/jsx-runtime"', `"${jsxRuntimeStubUrl}"`)
    .replaceAll("'react/jsx-runtime'", `'${jsxRuntimeStubUrl}'`)
    .replaceAll("'react'", `'${reactStubUrl}'`)
    .replaceAll('"react"', `"${reactStubUrl}"`)
    .replaceAll("'lucide-react'", `'${lucideStubUrl}'`)
    .replaceAll('"lucide-react"', `"${lucideStubUrl}"`)
    .replaceAll("'../api'", `'${apiStubUrl}'`)
    .replaceAll('"../api"', `"${apiStubUrl}"`)
    .replaceAll("'../i18n'", `'${i18nStubUrl}'`)
    .replaceAll('"../i18n"', `"${i18nStubUrl}"`)
    .replaceAll("'../components/ui'", `'${uiStubUrl}'`)
    .replaceAll('"../components/ui"', `"${uiStubUrl}"`)
    .replaceAll("'../components/AppLink'", `'${appLinkUrl}'`)
    .replaceAll('"../components/AppLink"', `"${appLinkUrl}"`)
    .replaceAll("'../linkPolicy'", `'${linkPolicyUrl}'`)
    .replaceAll('"../linkPolicy"', `"${linkPolicyUrl}"`)
    .replaceAll("'../pages/pageText'", `'${pageTextStubUrl}'`)
    .replaceAll('"../pages/pageText"', `"${pageTextStubUrl}"`)
  const { openForward } = await import(toDataUrl(portsJs))

  // iOS 18 standalone: skips about:blank popup, fetches /api/forwards, breaks out to full Safari
  setBrowserEnv(ios18Phone)
  apiCalls.length = 0
  const fwdIos = await openForward(7, 3000, '/dash', undefined, '#panel')
  assert.ok(fwdIos)
  assert.equal(apiCalls.length, 1)
  assert.equal(opened.length, 0, 'iOS standalone openForward must NOT call window.open("about:blank")')
  assert.deepEqual(assigned, ['x-safari-https://corral.example.com/fwd/tok123/?return=%2Fdash#panel'])

  // Desktop: preserves window.open('about:blank', '_blank') + opener=null + win.location.href
  setBrowserEnv(macDesktop)
  apiCalls.length = 0
  const fwdDesk = await openForward(7, 3000, '/dash', undefined, '#panel')
  assert.ok(fwdDesk)
  assert.equal(opened.length, 1)
  assert.equal(opened[0].url, 'about:blank')
  assert.equal(opened[0].win.opener, null)
  assert.equal(opened[0].win.location.href, '/fwd/tok123/?return=%2Fdash#panel')
  assert.deepEqual(assigned, [])

  console.log('notion-pwa-split: linkPolicy, AppLink, PortsDialog, and Conversation source/unit checks passed')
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
        if (opcode === 0x9) continue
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
  html, body { margin: 0; padding: 0; width: 100%; height: 100%; font-family: var(--font-ui); overflow: hidden; }
  .mock-rail { position: fixed; left: 0; top: 0; bottom: 0; width: var(--wb-rail); background: var(--term-chrome); border-right: 1px solid var(--term-line); }
  .mock-status { position: fixed; left: var(--wb-rail); right: 0; bottom: 0; height: var(--wb-status); background: var(--term-chrome); border-top: 1px solid var(--term-line); }
  .wb-on .wb-agent-layout {
    position: fixed;
    left: var(--wb-rail);
    right: 0;
    top: 0;
    bottom: var(--wb-status);
    display: flex;
    min-width: 0;
  }
  .wb-side-slot { width: 0; flex: none; }
  .wb-agent-main { flex: 1; min-width: 0; display: flex; flex-direction: column; }
  .agent-groups { flex: 1; min-width: 0; min-height: 0; display: flex; }
  .agent-pane-view { flex: 1 1 50%; min-width: 0; display: flex; flex-direction: column; border-right: 1px solid var(--term-line); }
  .agent-pane-view:last-child { border-right: 0; }
  .convo { flex: 1; min-width: 0; display: flex; flex-direction: column; background: var(--term-bg); color: var(--term-fg); }
  .convo-main { flex: 1; min-width: 0; display: flex; flex-direction: column; }
  .mock-convo-body { flex: 1; padding: 12px; color: var(--term-fg-3); font-size: 13px; }
</style>
<script>
const TERM_VIEW_MIN = 900;
const svgChat = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75"><path d="M14 9a2 2 0 0 1-2 2H6l-4 4V4a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2z"/></svg>';
const svgTerm = '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75"><rect width="18" height="18" x="3" y="3" rx="2"/><path d="m7 15 4-4-4-4"/><path d="M13 15h4"/></svg>';
const svgMore = '<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75"><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/><circle cx="5" cy="12" r="1"/></svg>';

function renderBarControls(bar, canTermView) {
  const slot = bar.querySelector('.js-term-slot');
  if (canTermView) {
    slot.innerHTML =
      '<div class="convo-viewseg" role="radiogroup" aria-label="View">' +
        '<button type="button" role="radio" aria-checked="true" class="convo-viewseg-btn is-on" aria-label="Chat">' + svgChat + '</button>' +
        '<button type="button" role="radio" aria-checked="false" class="convo-viewseg-btn" aria-label="Terminal">' + svgTerm + '</button>' +
      '</div>';
  } else {
    slot.innerHTML =
      '<button type="button" class="icon-btn convo-bar-term" aria-label="Terminal">' + svgTerm + '</button>';
  }
}

window.__renderSplitWorkbench = function(theme) {
  document.documentElement.className = theme === 'dark' ? 'dark term-dark' : 'light';
  const isPhone = window.innerWidth < 760;
  const paneHtml = (id, title, focused) =>
    '<div class="agent-pane-view' + (focused ? ' is-focused' : '') + '" id="pane-' + id + '">' +
      '<div class="convo" id="convo-' + id + '">' +
        '<div class="convo-main">' +
          '<header class="convo-bar" id="bar-' + id + '">' +
            '<span class="convo-bar-name">' + title + '</span>' +
            '<span class="convo-bar-status is-done"><span class="convo-bar-status-main">Idle</span></span>' +
            '<span class="js-term-slot" style="display:contents"></span>' +
            '<button type="button" class="icon-btn convo-bar-more" aria-label="More">' + svgMore + '</button>' +
          '</header>' +
          '<div class="mock-convo-body">Conversation ' + id + '</div>' +
        '</div>' +
      '</div>' +
    '</div>';

  if (isPhone) {
    document.body.innerHTML =
      '<div class="term-root agents-chat ' + theme + '">' +
        paneHtml('left', 'Primary Agent Session — Very Long Title For Overflow Check', true) +
      '</div>';
  } else {
    document.body.innerHTML =
      '<div class="term-root agents-chat wb-on ' + theme + '">' +
        '<div class="mock-rail"></div>' +
        '<div class="wb-agent-layout" id="wb-layout">' +
          '<div class="wb-side-slot"></div>' +
          '<div class="wb-agent-main">' +
            '<div class="agent-groups is-split" id="agent-groups">' +
              paneHtml('left', 'Primary Split Agent — Left Group', true) +
              paneHtml('right', 'Secondary Split Agent — Right Group', false) +
            '</div>' +
          '</div>' +
        '</div>' +
        '<div class="mock-status"></div>' +
      '</div>';
  }

  // Run the exact Conversation.tsx ResizeObserver measurement logic for left (side=truthy) and right (side=undefined)
  const measurePane = (id, hasSide) => {
    const el = document.getElementById('convo-' + id);
    if (!el) return null;
    const box = hasSide ? (el.closest('.wb-agent-layout') || el) : el;
    const wbBox = el.closest('.wb-agent-layout') || box;
    const viewW = box.clientWidth;
    const wbW = wbBox.clientWidth;
    const canTermView = (wbW || viewW) >= TERM_VIEW_MIN;
    const bar = document.getElementById('bar-' + id);
    renderBarControls(bar, canTermView);

    const barRect = bar.getBoundingClientRect();
    const viewseg = bar.querySelector('.convo-viewseg');
    const viewsegBtns = [...bar.querySelectorAll('.convo-viewseg-btn')];
    const termBtn = bar.querySelector('.convo-bar-term');
    const interactive = [...bar.querySelectorAll('button')].map((b) => {
      const r = b.getBoundingClientRect();
      return {
        cls: b.className,
        left: r.left,
        right: r.right,
        top: r.top,
        bottom: r.bottom,
        width: r.width,
        height: r.height,
      };
    });

    let overlap = false;
    for (let i = 0; i < interactive.length; i++) {
      for (let j = i + 1; j < interactive.length; j++) {
        const a = interactive[i];
        const b = interactive[j];
        if (a.left < b.right - 0.5 && a.right > b.left + 0.5 && a.top < b.bottom - 0.5 && a.bottom > b.top + 0.5) {
          overlap = true;
        }
      }
    }
    const outOfBar = interactive.some(
      (b) => b.left < barRect.left - 1 || b.right > barRect.right + 1 || b.top < barRect.top - 1 || b.bottom > barRect.bottom + 1,
    );

    return {
      viewW,
      wbW,
      canTermView,
      hasViewseg: !!viewseg,
      viewsegBtnCount: viewsegBtns.length,
      hasTermBtn: !!termBtn,
      barOverflowX: bar.scrollWidth > bar.clientWidth + 1,
      overlap,
      outOfBar,
      buttons: interactive,
    };
  };

  const left = measurePane('left', true);
  const right = isPhone ? null : measurePane('right', false);
  return {
    viewportW: window.innerWidth,
    docOverflowX: document.documentElement.scrollWidth > document.documentElement.clientWidth + 1,
    left,
    right,
  };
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
  const userDataDir = mkdtempSync(join(baseDir, 'notion-pwa-split-chrome-'))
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

    await cdp('Page.enable')
    await cdp('Page.navigate', { url: `http://127.0.0.1:${port}/` })
    await new Promise((r) => setTimeout(r, 250))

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
        const snap = await evalJson(`window.__renderSplitWorkbench(${JSON.stringify(theme)})`)
        const tag = `${vp.w}x${vp.h}-${theme}`
        assert.equal(snap.docOverflowX, false, `${tag}: document horizontal overflow`)

        if (vp.w >= 1280) {
          assert.ok(snap.left && snap.right, `${tag}: expected both left and right split panes`)
          // Confirm the exact root-cause condition at 1280/1440: right pane's own viewW < 900, yet wbW >= 900!
          if (vp.w <= 1440) {
            assert.ok(
              snap.right.viewW < 900,
              `${tag}: expected right split pane own viewW < 900 (got ${snap.right.viewW})`,
            )
          }
          for (const [sideName, p] of [['left', snap.left], ['right', snap.right]]) {
            assert.ok(p.wbW >= 900, `${tag} ${sideName}: expected wbW >= 900 (got ${p.wbW})`)
            assert.equal(p.canTermView, true, `${tag} ${sideName}: expected canTermView=true`)
            assert.equal(p.hasViewseg, true, `${tag} ${sideName}: expected .convo-viewseg to render`)
            assert.equal(p.viewsegBtnCount, 2, `${tag} ${sideName}: expected 2 radio buttons inside .convo-viewseg`)
            assert.equal(p.hasTermBtn, false, `${tag} ${sideName}: expected .convo-bar-term hidden when viewseg shown`)
            assert.equal(p.barOverflowX, false, `${tag} ${sideName}: .convo-bar horizontal overflow`)
            assert.equal(p.overlap, false, `${tag} ${sideName}: .convo-bar buttons overlap`)
            assert.equal(p.outOfBar, false, `${tag} ${sideName}: .convo-bar buttons exceed bar bounds`)
          }
        } else {
          // 390 and 820: wbW < 900 -> .convo-viewseg hidden, .convo-bar-term shown cleanly
          const panes = snap.right ? [['left', snap.left], ['right', snap.right]] : [['left', snap.left]]
          for (const [sideName, p] of panes) {
            assert.ok(p.wbW < 900, `${tag} ${sideName}: expected wbW < 900 (got ${p.wbW})`)
            assert.equal(p.canTermView, false, `${tag} ${sideName}: expected canTermView=false`)
            assert.equal(p.hasViewseg, false, `${tag} ${sideName}: expected .convo-viewseg hidden`)
            assert.equal(p.hasTermBtn, true, `${tag} ${sideName}: expected .convo-bar-term rendered`)
            assert.equal(p.barOverflowX, false, `${tag} ${sideName}: .convo-bar horizontal overflow`)
            assert.equal(p.overlap, false, `${tag} ${sideName}: .convo-bar buttons overlap`)
            assert.equal(p.outOfBar, false, `${tag} ${sideName}: .convo-bar buttons exceed bar bounds`)
          }
        }
      }
    }
    console.log('notion-pwa-split: headless Chrome multi-viewport checks (390/820/1280/1440/2560 x light/dark) passed')
  } finally {
    try { ws?.close() } catch {}
    await stopProcessGroup(chrome)
    await closeHttpServer(server)
    rmSync(userDataDir, { recursive: true, force: true })
  }
}

await runUnitAndBehavioralChecks()
const bin = findChromium()
if (!bin) {
  console.log('notion-pwa-split: skipping headless Chrome checks (no Chromium binary found)')
} else {
  await runBrowserChecks(bin)
}
