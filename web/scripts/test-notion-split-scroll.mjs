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
import { build as viteBuild } from 'vite'
import { closeHttpServer, stopProcessGroup, testBrowserFlags, waitPageTarget, waitViewportReady } from './cdp-target.mjs'

const here = dirname(fileURLToPath(import.meta.url))
const webDir = resolve(here, '..')

const appCss = readFileSync(join(webDir, 'src/styles/app.css'), 'utf8')
const termCss = readFileSync(join(webDir, 'src/styles/terminal.css'), 'utf8')
const convoPerfSrc = readFileSync(join(webDir, 'src/terminal/convoPerf.ts'), 'utf8')
const agentsChatSrc = readFileSync(join(webDir, 'src/pages/AgentsChat.tsx'), 'utf8')
const convoSrc = readFileSync(join(webDir, 'src/terminal/Conversation.tsx'), 'utf8')
const uiSrc = readFileSync(join(webDir, 'src/components/ui.tsx'), 'utf8')

function transpileEsm(src) {
  return ts.transpileModule(src, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
    },
  }).outputText
}

function toDataUrl(js) {
  return `data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
}

// Exact model of React Fiber's reconcileChildrenArray / placeChild (`lastPlacedIndex`):
// existing fibers with `oldIndex < lastPlacedIndex` receive a Placement flag (DOM
// `insertBefore` move, which resets descendant `scrollTop = 0` in browsers).
// Brand-new fibers (`oldIndex === undefined`) are inserted without advancing `lastPlacedIndex`.
function reactMovedExistingKeys(prevOrder, nextOrder) {
  const prevIdx = new Map(prevOrder.map((id, i) => [id, i]))
  let lastPlacedIndex = 0
  const moved = []
  for (const id of nextOrder) {
    const oldIdx = prevIdx.get(id)
    if (oldIdx === undefined) continue
    if (oldIdx < lastPlacedIndex) moved.push(id)
    else lastPlacedIndex = oldIdx
  }
  return moved
}

function legacySlotIndexOrder(entries, visibleSlotBySlotId) {
  return [...entries].sort(([idA], [idB]) => {
    const sa = visibleSlotBySlotId.get(idA)
    const sb = visibleSlotBySlotId.get(idB)
    if (sa && sb) return sa.slotIndex - sb.slotIndex
    if (sa) return -1
    if (sb) return 1
    return 0
  })
}

async function runUnitChecks() {
  // 1. Source invariants in AgentsChat.tsx and Conversation.tsx
  assert.match(
    agentsChatSrc,
    /const committedDrawnOrderRef = useRef<string\[\]>\(\[\]\)/,
    'AgentsChat.tsx must track committedDrawnOrderRef',
  )
  assert.match(
    agentsChatSrc,
    /const orderedDrawnEntries = orderDrawnSlotEntries\(\s*next\.entries\(\),\s*visibleSlotBySlotId,\s*committedDrawnOrderRef\.current,?\s*\)/,
    'AgentsChat.tsx must compute orderedDrawnEntries via orderDrawnSlotEntries',
  )
  assert.match(
    agentsChatSrc,
    /useLayoutEffect\(\(\) => \{\s*const w = drawing\.current[\s\S]*?committedDrawnOrderRef\.current = w\.orderedIds/,
    'AgentsChat.tsx must update committedDrawnOrderRef inside useLayoutEffect (commit phase)',
  )
  assert.match(
    agentsChatSrc,
    /if \(drawnAuthSig\.current !== curAuthSig\) \{[\s\S]*?committedDrawnOrderRef\.current = \[\]/,
    'AgentsChat.tsx must reset committedDrawnOrderRef on auth-switch reset',
  )
  assert.match(
    convoSrc,
    /const note = useCallback\(\(\) => \{\s*const el = box\.current\s*const c = col\.current\s*if \(!el \|\| !c\) return\s*if \(el\.clientHeight <= 0\) return/,
    'Conversation.tsx note() must bail out when el.clientHeight <= 0',
  )
  assert.match(
    convoSrc,
    /const onScroll = \(\) => \{\s*clearBottomCollapseTimer\(\)\s*if \(el\.clientHeight <= 0\) return/,
    'Conversation.tsx onScroll() must bail out when el.clientHeight <= 0',
  )
  assert.match(
    uiSrc,
    /function isSupersededByOtherFocusedSplitGroup\(el: HTMLElement \| null\): boolean[\s\S]*?if \(!isSupersededByOtherFocusedSplitGroup\(prev\) && tryFocus\(prev\)\) return/,
    'ui.tsx restoreFocus() must skip prev when superseded by another visible focused split group',
  )
  assert.match(
    uiSrc,
    /const focusedPane = termRoot\.querySelector<HTMLElement>\('\.agent-pane-view\.is-focused'\)[\s\S]*?focusedPane\.querySelector<HTMLElement>\('\.convo-dock \.composer-input'\)[\s\S]*?\.term-tab-main\[aria-current="page"\]/,
    'ui.tsx restoreFocus() must scope fallback focus to .agent-pane-view.is-focused / .agent-group-bar.is-focused (.term-tab-main) first',
  )

  const { orderDrawnSlotEntries, reconcileDrawnViewPool } = await import(toDataUrl(transpileEsm(convoPerfSrc)))

  // 2. Prove the legacy slotIndex sort triggers a DOM move on the untouched right split pane
  {
    const prev = ['slot-A', 'slot-B', 'slot-C']
    const entries = new Map([['slot-A', 1], ['slot-B', 2], ['slot-C', 3]])
    const visible = new Map([['slot-C', { slotIndex: 0 }], ['slot-B', { slotIndex: 1 }]])

    const legacyIds = legacySlotIndexOrder(entries.entries(), visible).map(([id]) => id)
    assert.deepEqual(legacyIds, ['slot-C', 'slot-B', 'slot-A'])
    assert.ok(
      reactMovedExistingKeys(prev, legacyIds).includes('slot-B'),
      'legacy slotIndex sort must reproduce the React insertBefore move on untouched right pane slot-B',
    )

    const fixedIds = orderDrawnSlotEntries(entries.entries(), visible, prev).map(([id]) => id)
    assert.deepEqual(fixedIds, ['slot-B', 'slot-C', 'slot-A'])
    assert.deepEqual(
      reactMovedExistingKeys(prev, fixedIds),
      ['slot-A'],
      'orderDrawnSlotEntries must move ONLY newly-hidden slot-A, never visible slot-B or promoted slot-C',
    )
  }

  // 3. Exhaustive multi-step workflow matrix with reconcileDrawnViewPool + orderDrawnSlotEntries
  const runWorkflow = (name, steps) => {
    let seq = 0
    let pool = new Map()
    let committedOrder = []
    let prevVisibleSet = new Set()

    for (let stepIdx = 0; stepIdx < steps.length; stepIdx++) {
      const step = steps[stepIdx]
      const workspaceTabs = new Map(step.tabs.map((t) => [t.tabId, { key: t.key, preview: !!t.preview }]))
      const visibleReqs = step.visible.map((v) => ({
        tabId: v.tabId,
        entryKey: v.key,
        sid: v.key,
        pane: '%1',
        isPreview: !!v.preview,
        renderEl: (slotId) => slotId,
      }))

      const res = reconcileDrawnViewPool({
        prev: pool,
        visible: visibleReqs,
        workspaceTabs,
        closedEntryKeys: new Set(step.closed ?? []),
        waitingEntryKeys: new Set(),
        protectedSlotIds: new Set(),
        now: 1000 + stepIdx * 10,
        makeSlotId: () => `v-${++seq}`,
        makeBox: () => ({}),
        maxDrawn: step.maxDrawn ?? 3,
        maxPreviewPool: step.maxPreviewPool ?? 2,
      })

      const visibleSlotBySlotId = new Map()
      for (let slotIndex = 0; slotIndex < step.visible.length; slotIndex++) {
        const slotId = res.visibleSlotByTabId.get(step.visible[slotIndex].tabId)
        assert.ok(slotId, `${name} step ${stepIdx}: missing slotId`)
        visibleSlotBySlotId.set(slotId, { slotIndex })
      }

      const ordered = orderDrawnSlotEntries(res.next.entries(), visibleSlotBySlotId, committedOrder)
      const nextOrder = ordered.map(([id]) => id)

      // Invariant A: exact key preservation, no duplicates
      assert.equal(nextOrder.length, res.next.size, `${name} step ${stepIdx}: length mismatch`)
      assert.equal(new Set(nextOrder).size, res.next.size, `${name} step ${stepIdx}: duplicate keys`)

      // Invariant B: all visible slots precede all hidden slots
      let seenHidden = false
      for (const id of nextOrder) {
        const isVis = visibleSlotBySlotId.has(id)
        if (!isVis) seenHidden = true
        else assert.equal(seenHidden, false, `${name} step ${stepIdx}: visible slot ${id} appeared after hidden slot (${nextOrder.join(',')})`)
      }

      // Invariant C: ZERO React insertBefore moves on any visible slot (still-visible OR promoted warm-pool!)
      const moved = reactMovedExistingKeys(committedOrder, nextOrder)
      const movedVisible = moved.filter((id) => visibleSlotBySlotId.has(id))
      assert.deepEqual(
        movedVisible,
        [],
        `${name} step ${stepIdx} (${step.label}): visible slot(s) moved by React! prev=${committedOrder.join(',')} next=${nextOrder.join(',')} moved=${moved.join(',')}`,
      )

      // Invariant D: Specifically assert still-visible slots stayed stationary
      const stillVisibleMoved = moved.filter((id) => prevVisibleSet.has(id) && visibleSlotBySlotId.has(id))
      assert.deepEqual(stillVisibleMoved, [], `${name} step ${stepIdx}: still-visible slot moved`)

      // Invariant E: On cold start (empty committedOrder), visible slots respect slotIndex 0 -> 1
      if (committedOrder.length === 0 && step.visible.length === 2) {
        const s0 = res.visibleSlotByTabId.get(step.visible[0].tabId)
        const s1 = res.visibleSlotByTabId.get(step.visible[1].tabId)
        assert.equal(nextOrder[0], s0, `${name} step ${stepIdx}: cold start slot 0 should be first`)
        assert.equal(nextOrder[1], s1, `${name} step ${stepIdx}: cold start slot 1 should be second`)
      }

      pool = res.next
      committedOrder = nextOrder
      prevVisibleSet = new Set(visibleSlotBySlotId.keys())
    }
  }

  const T = (tabId, key, preview = false) => ({ tabId, key, preview })

  runWorkflow('left-switches-right-pinned', [
    { label: 'initial split A|B', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tA', 'A'), T('tB', 'B')] },
    { label: 'left to C (new)', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tC', 'C'), T('tB', 'B')] },
    { label: 'left back to A (warm)', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tA', 'A'), T('tB', 'B')] },
    { label: 'left back to C (warm)', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tC', 'C'), T('tB', 'B')] },
    { label: 'left to D (new, evicts A)', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tD', 'D'), T('tB', 'B')] },
    { label: 'left to C (warm)', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tC', 'C'), T('tB', 'B')] },
    { label: 'left to A (remount)', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tA', 'A'), T('tB', 'B')] },
    { label: 'swap left <-> right (B|A)', tabs: [T('tA', 'A'), T('tC', 'C'), T('tD', 'D'), T('tB', 'B')], visible: [T('tB', 'B'), T('tA', 'A')] },
    { label: 'close left split (only A)', tabs: [T('tA', 'A'), T('tC', 'C')], visible: [T('tA', 'A')], closed: ['B'] },
    { label: 're-split A|C (warm)', tabs: [T('tA', 'A'), T('tC', 'C')], visible: [T('tA', 'A'), T('tC', 'C')] },
  ])

  runWorkflow('right-switches-left-pinned', [
    { label: 'initial split A|B', tabs: [T('tA', 'A'), T('tB', 'B'), T('tC', 'C'), T('tD', 'D')], visible: [T('tA', 'A'), T('tB', 'B')] },
    { label: 'right to C (new)', tabs: [T('tA', 'A'), T('tB', 'B'), T('tC', 'C'), T('tD', 'D')], visible: [T('tA', 'A'), T('tC', 'C')] },
    { label: 'right to B (warm)', tabs: [T('tA', 'A'), T('tB', 'B'), T('tC', 'C'), T('tD', 'D')], visible: [T('tA', 'A'), T('tB', 'B')] },
    { label: 'right to D (new)', tabs: [T('tA', 'A'), T('tB', 'B'), T('tC', 'C'), T('tD', 'D')], visible: [T('tA', 'A'), T('tD', 'D')] },
    { label: 'right to B (warm)', tabs: [T('tA', 'A'), T('tB', 'B'), T('tC', 'C'), T('tD', 'D')], visible: [T('tA', 'A'), T('tB', 'B')] },
  ])

  runWorkflow('preview-warm-pool-and-larger-budget', [
    { label: 'initial split A|B', maxDrawn: 5, tabs: [T('tL', 'A', true), T('tR', 'B')], visible: [T('tL', 'A', true), T('tR', 'B')] },
    { label: 'left preview -> C', maxDrawn: 5, tabs: [T('tL', 'C', true), T('tR', 'B')], visible: [T('tL', 'C', true), T('tR', 'B')] },
    { label: 'left preview -> D', maxDrawn: 5, tabs: [T('tL', 'D', true), T('tR', 'B')], visible: [T('tL', 'D', true), T('tR', 'B')] },
    { label: 'left preview -> A (warm hit)', maxDrawn: 5, tabs: [T('tL', 'A', true), T('tR', 'B')], visible: [T('tL', 'A', true), T('tR', 'B')] },
    { label: 'left preview -> C (warm hit)', maxDrawn: 5, tabs: [T('tL', 'C', true), T('tR', 'B')], visible: [T('tL', 'C', true), T('tR', 'B')] },
    { label: 'both panes switch to new E|F', maxDrawn: 5, tabs: [T('tL', 'E', true), T('tR', 'F')], visible: [T('tL', 'E', true), T('tR', 'F')] },
  ])

  console.log('notion-split-scroll: source invariants and multi-step React Fiber reconciliation matrix passed')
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

async function buildReactHarnessBundle() {
  const virtualId = join(webDir, '__split_scroll_harness__.js')
  const convoPerfPath = JSON.stringify(join(webDir, 'src/terminal/convoPerf.ts'))
  const uiPath = JSON.stringify(join(webDir, 'src/components/ui.tsx'))
  const harnessSource = `
import React, { Activity, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { flushSync } from 'react-dom'
import { orderDrawnSlotEntries } from ${convoPerfPath}
import { restoreFocus } from ${uiPath}

const ITEMS = Array.from({ length: 120 }, (_, i) => i + 1)

function PaneConvo({ slotId, label, disabledComposer, tracker }) {
  const scrollRef = useRef(null)
  const stuckRef = useRef(true)
  const [away, setAway] = useState(false)
  const didRef = useRef({ top: 0, h: 0, ch: 0 })

  useEffect(() => {
    const el = scrollRef.current
    if (!el) return
    const atEnd = () => el.scrollHeight - el.scrollTop - el.clientHeight < 48
    const syncDims = () => {
      didRef.current.top = el.scrollTop
      didRef.current.h = el.scrollHeight
      didRef.current.ch = el.clientHeight
    }
    syncDims()
    const onScroll = () => {
      tracker.scrollEvents[slotId] = (tracker.scrollEvents[slotId] || 0) + 1
      if (el.clientHeight <= 0) return
      const top = el.scrollTop
      const laidOut = el.scrollHeight !== didRef.current.h || el.clientHeight !== didRef.current.ch
      didRef.current.top = top
      didRef.current.h = el.scrollHeight
      didRef.current.ch = el.clientHeight
      if (stuckRef.current && !atEnd() && !laidOut) {
        stuckRef.current = false
      }
      setAway(!stuckRef.current && !atEnd())
    }
    el.addEventListener('scroll', onScroll, { passive: true })
    tracker.controls[slotId] = {
      setScroll(top, stuck) {
        stuckRef.current = stuck
        el.scrollTop = top
        syncDims()
        setAway(!stuck && !atEnd())
      },
      getState() {
        return {
          scrollTop: el.scrollTop,
          maxScroll: Math.max(0, el.scrollHeight - el.clientHeight),
          clientHeight: el.clientHeight,
          stuck: stuckRef.current,
          away: !!scrollRef.current?.parentElement?.querySelector('.convo-latest-pill'),
          scrollEvents: tracker.scrollEvents[slotId] || 0,
        }
      },
    }
    return () => {
      el.removeEventListener('scroll', onScroll)
      delete tracker.controls[slotId]
    }
  }, [slotId, tracker])

  return React.createElement(
    'div',
    { className: 'convo', 'data-slot-id': slotId },
    React.createElement(
      'div',
      { className: 'convo-main' },
      React.createElement(
        'header',
        { className: 'convo-bar' },
        React.createElement('span', { className: 'convo-bar-name' }, label),
      ),
      React.createElement(
        'div',
        { className: 'convo-scroll-wrap', style: { flex: 1, minHeight: 0, position: 'relative', display: 'flex', flexDirection: 'column' } },
        React.createElement(
          'div',
          {
            ref: scrollRef,
            className: 'convo-scroll',
            'data-scroll-id': slotId,
            style: { flex: 1, minHeight: 0, overflowY: 'auto', padding: '8px 12px' },
          },
          ITEMS.map((n) =>
            React.createElement(
              'div',
              {
                key: n,
                style: { height: '42px', marginBottom: '6px', padding: '8px 10px', borderRadius: '6px', background: 'rgba(128,128,128,0.12)' },
              },
              label + ' message #' + n,
            ),
          ),
        ),
        away
          ? React.createElement(
              'button',
              { type: 'button', className: 'convo-latest-pill', style: { position: 'absolute', right: '12px', bottom: '12px' } },
              'Latest',
            )
          : null,
      ),
      React.createElement(
        'div',
        { className: 'convo-dock', style: { flex: 'none', padding: '6px 12px', display: 'flex', gap: '8px', alignItems: 'center' } },
        React.createElement('textarea', {
          className: 'composer-input',
          'data-composer-id': slotId,
          disabled: !!disabledComposer,
          rows: 1,
          style: { flex: 1, height: '28px' },
        }),
        React.createElement('button', { type: 'button', 'data-pane-btn': slotId }, 'Send'),
      ),
    ),
  )
}

function SplitHarness({ mode, state, tracker }) {
  const committedOrderRef = useRef([])
  const focusedSlot = state.focusedSlot ?? 0
  tracker.focusedSlot = focusedSlot
  const disabledSet = new Set(state.disabledComposers ?? [])
  const visibleMap = new Map()
  for (let i = 0; i < state.visible.length; i++) {
    visibleMap.set(state.visible[i], { slotIndex: i })
  }
  const entries = state.pool.map((id) => [id, id])
  const ordered =
    mode === 'legacy'
      ? [...entries].sort(([a], [b]) => {
          const sa = visibleMap.get(a)
          const sb = visibleMap.get(b)
          if (sa && sb) return sa.slotIndex - sb.slotIndex
          if (sa) return -1
          if (sb) return 1
          return 0
        })
      : orderDrawnSlotEntries(entries, visibleMap, committedOrderRef.current)

  useLayoutEffect(() => {
    committedOrderRef.current = ordered.map(([id]) => id)
  })

  return React.createElement(
    'div',
    { className: 'term-root agents-chat ' + (state.theme || 'light'), style: { width: '100vw', height: '100vh', display: 'flex', flexDirection: 'column' } },
    React.createElement(
      'div',
      {
        className: 'agent-groups is-split' + (state.splitCol ? ' is-split-col' : ''),
        style: { '--split-pct': '50%' },
      },
      React.createElement(
        'header',
        { className: 'term-bar agent-group-bar is-slot-0' + (focusedSlot === 0 ? ' is-focused' : '') },
        React.createElement('button', { type: 'button', className: 'icon-btn', 'data-bar-extra': 'left' }, 'Menu'),
        React.createElement(
          'div',
          { className: 'term-tab', 'aria-current': 'page' },
          React.createElement(
            'button',
            { type: 'button', className: 'term-tab-main', 'aria-current': 'page', 'data-bar-tab': 'left' },
            'Left Group',
          ),
        ),
      ),
      React.createElement(
        'header',
        { className: 'term-bar agent-group-bar is-slot-1' + (focusedSlot === 1 ? ' is-focused' : '') },
        React.createElement(
          'div',
          { className: 'term-tab', 'aria-current': 'page' },
          React.createElement(
            'button',
            { type: 'button', className: 'term-tab-main', 'aria-current': 'page', 'data-bar-tab': 'right' },
            'Right Group',
          ),
        ),
      ),
      React.createElement('div', { className: 'convo-split-grip agent-split-grip' + (state.splitCol ? ' is-col' : '') }),
      ordered.map(([slotId]) => {
        const slot = visibleMap.get(slotId)
        const isVis = !!slot
        const isFocused = !!slot && slot.slotIndex === focusedSlot
        const cls = 'term-body agent-pane-view' + (slot ? ' is-slot-' + slot.slotIndex + (isFocused ? ' is-focused' : '') : '')
        return React.createElement(
          Activity,
          { key: slotId, mode: isVis ? 'visible' : 'hidden' },
          React.createElement(
            'div',
            {
              className: cls,
              'data-pane-id': slotId,
              'data-vis': isVis ? '1' : '0',
              onFocusCapture: () => {
                tracker.focusCaptured.push(slotId)
                if (slot) tracker.focusedSlot = slot.slotIndex
              },
            },
            React.createElement(PaneConvo, {
              slotId,
              label: 'Session ' + slotId,
              disabledComposer: disabledSet.has(slotId),
              tracker,
            }),
          ),
        )
      }),
    ),
  )
}

let root = null
let currentMode = 'fixed'
let tracker = { scrollEvents: {}, controls: {}, domAddedIds: [], focusCaptured: [] }
let groupsObserver = null
let savedPalettePrev = null
let mockPaletteEl = null

function attachGroupsObserver() {
  if (groupsObserver) {
    groupsObserver.disconnect()
    groupsObserver = null
  }
  const groups = document.querySelector('.agent-groups')
  if (!groups) return
  groupsObserver = new MutationObserver((records) => {
    for (const rec of records) {
      for (const node of rec.addedNodes) {
        if (node instanceof HTMLElement && node.classList.contains('agent-pane-view')) {
          tracker.domAddedIds.push(node.getAttribute('data-pane-id'))
        }
      }
    }
  })
  groupsObserver.observe(groups, { childList: true })
}

window.__mountHarness = (mode, initialState) => {
  const host = document.getElementById('app')
  if (groupsObserver) {
    groupsObserver.disconnect()
    groupsObserver = null
  }
  if (mockPaletteEl) {
    mockPaletteEl.remove()
    mockPaletteEl = null
  }
  if (root) {
    flushSync(() => root.unmount())
    root = null
  }
  currentMode = mode
  tracker = { scrollEvents: {}, controls: {}, domAddedIds: [], focusCaptured: [] }
  root = createRoot(host)
  flushSync(() => {
    root.render(React.createElement(SplitHarness, { mode: currentMode, state: initialState, tracker }))
  })
  attachGroupsObserver()
}

window.__updateHarness = (nextState) => {
  flushSync(() => {
    root.render(React.createElement(SplitHarness, { mode: currentMode, state: nextState, tracker }))
  })
}

window.__setPaneScroll = (slotId, top, stuck) => {
  tracker.controls[slotId].setScroll(top, stuck)
}

window.__resetScrollCounts = () => {
  tracker.scrollEvents = {}
  tracker.domAddedIds = []
  tracker.focusCaptured = []
}

window.__openMockPaletteFromComposer = (slotId) => {
  const composer = document.querySelector('[data-composer-id="' + slotId + '"]')
  if (!composer) throw new Error('missing composer for ' + slotId)
  composer.focus()
  savedPalettePrev = document.activeElement
  tracker.focusCaptured = []
  if (mockPaletteEl) mockPaletteEl.remove()
  mockPaletteEl = document.createElement('div')
  mockPaletteEl.setAttribute('role', 'dialog')
  const input = document.createElement('input')
  input.type = 'text'
  mockPaletteEl.appendChild(input)
  document.body.appendChild(mockPaletteEl)
  input.focus()
}

window.__closeMockPaletteAndRestoreFocus = () => {
  const paletteRoot = mockPaletteEl
  const prev = savedPalettePrev
  mockPaletteEl = null
  savedPalettePrev = null
  restoreFocus(prev, paletteRoot)
  if (paletteRoot) paletteRoot.remove()
  const active = document.activeElement
  return {
    activeTag: active?.tagName ?? null,
    activeClass: active?.className ?? null,
    activeComposerId: active?.getAttribute?.('data-composer-id') ?? null,
    activeBarTab: active?.getAttribute?.('data-bar-tab') ?? null,
    activePaneBtn: active?.getAttribute?.('data-pane-btn') ?? null,
    inFocusedPane: !!active?.closest?.('.agent-pane-view.is-focused'),
    inFocusedBar: !!active?.closest?.('.agent-group-bar.is-focused'),
    focusedSlot: tracker.focusedSlot,
    focusCaptured: [...tracker.focusCaptured],
  }
}

window.__measureHarness = () => {
  const groups = document.querySelector('.agent-groups')
  const panes = [...groups.querySelectorAll(':scope > .agent-pane-view')]
  const domOrder = panes.map((el) => ({
    id: el.getAttribute('data-pane-id'),
    vis: el.getAttribute('data-vis') === '1',
    slot0: el.classList.contains('is-slot-0'),
    slot1: el.classList.contains('is-slot-1'),
  }))
  const paneRects = {}
  for (const el of panes) {
    const id = el.getAttribute('data-pane-id')
    const r = el.getBoundingClientRect()
    paneRects[id] = {
      left: r.left,
      right: r.right,
      top: r.top,
      bottom: r.bottom,
      width: r.width,
      height: r.height,
      slot0: el.classList.contains('is-slot-0'),
      slot1: el.classList.contains('is-slot-1'),
    }
  }
  const slot0El = groups.querySelector(':scope > .agent-pane-view.is-slot-0')
  const slot1El = groups.querySelector(':scope > .agent-pane-view.is-slot-1')
  const r0 = slot0El ? slot0El.getBoundingClientRect() : null
  const r1 = slot1El ? slot1El.getBoundingClientRect() : null
  const states = {}
  for (const [id, ctrl] of Object.entries(tracker.controls)) {
    states[id] = ctrl.getState()
  }
  return {
    domOrder,
    domAddedIds: [...tracker.domAddedIds],
    paneRects,
    slot0Rect: r0 ? { left: r0.left, right: r0.right, top: r0.top, bottom: r0.bottom, width: r0.width, height: r0.height } : null,
    slot1Rect: r1 ? { left: r1.left, right: r1.right, top: r1.top, bottom: r1.bottom, width: r1.width, height: r1.height } : null,
    states,
  }
}
`

  const res = await viteBuild({
    configFile: false,
    root: webDir,
    logLevel: 'silent',
    define: { 'process.env.NODE_ENV': '"production"' },
    plugins: [
      {
        name: 'split-scroll-harness-entry',
        resolveId(id) {
          if (id === virtualId) return virtualId
          return null
        },
        load(id) {
          if (id === virtualId) return harnessSource
          return null
        },
      },
    ],
    build: {
      write: false,
      minify: false,
      lib: {
        entry: virtualId,
        formats: ['es'],
        fileName: () => 'harness.js',
      },
    },
  })
  const outputs = Array.isArray(res) ? res : [res]
  const chunk = outputs[0]?.output?.find((o) => o.type === 'chunk')
  assert.ok(chunk?.code, 'failed to bundle React 19 split-scroll harness')
  return chunk.code
}

async function runBrowserChecks(bin) {
  const baseDir = join(homedir(), 'tmp', 'corral-devtools')
  mkdirSync(baseDir, { recursive: true })
  const tempDir = mkdtempSync(join(baseDir, 'notion-split-scroll-'))
  const userDataDir = join(tempDir, 'chrome-profile')
  mkdirSync(userDataDir, { recursive: true })

  let chrome = null
  let server = null
  let ws = null

  try {
    const bundleJs = await buildReactHarnessBundle()
    const html = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<style>${appCss}\n${termCss}</style>
<style>
  html, body, #app { margin: 0; padding: 0; width: 100%; height: 100%; overflow: hidden; }
  .convo { flex: 1; min-width: 0; min-height: 0; display: flex; flex-direction: column; }
  .convo-main { flex: 1; min-width: 0; min-height: 0; display: flex; flex-direction: column; }
</style>
</head>
<body>
<div id="app"></div>
<script type="module" src="/harness.js"></script>
</body>
</html>`

    server = http.createServer((req, res) => {
      if (req.url === '/harness.js') {
        res.writeHead(200, { 'Content-Type': 'application/javascript; charset=utf-8' })
        res.end(bundleJs)
        return
      }
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' })
      res.end(html)
    })
    await new Promise((r) => server.listen(0, '127.0.0.1', r))
    const port = server.address().port
    const debugPort = 20000 + Math.floor(Math.random() * 20000)

    chrome = spawn(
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

    const target = await waitPageTarget(debugPort, 60000)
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
    const waitHarnessReady = async () => {
      const deadline = Date.now() + 15000
      while (Date.now() < deadline) {
        const ready = await evalJson('typeof window.__mountHarness === "function"')
        if (ready) return
        await new Promise((r) => setTimeout(r, 50))
      }
      throw new Error('React harness module did not initialize within 15s')
    }
    await waitHarnessReady()

    const settleFrames = () =>
      evalJson('new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(r, 30))))')

    // -------------------------------------------------------------------------
    // A. Negative proof in real Chromium: legacy slotIndex comparator DOES reset
    //    Right pane B scrollTop -> 0 and sets away=true when Left switches A -> C.
    // -------------------------------------------------------------------------
    await cdp('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 2, mobile: false })
    await waitViewportReady(evalJson, 1440, 900, { mobile: false })
    await evalJson(`window.__mountHarness('legacy', { pool: ['A', 'B', 'C'], visible: ['A', 'B'], splitCol: false, theme: 'light' })`)
    await settleFrames()
    await evalJson(`window.__setPaneScroll('B', 640, false)`)
    await settleFrames()
    await evalJson(`window.__resetScrollCounts()`)
    await evalJson(`window.__updateHarness({ pool: ['A', 'B', 'C'], visible: ['C', 'B'], splitCol: false, theme: 'light' })`)
    await settleFrames()
    const legacySnap = await evalJson(`window.__measureHarness()`)
    assert.equal(
      legacySnap.states.B.scrollTop,
      0,
      `negative proof expected legacy sort to reset B.scrollTop to 0 via React insertBefore (got ${legacySnap.states.B.scrollTop})`,
    )
    assert.ok(
      legacySnap.domAddedIds.includes('B'),
      `negative proof expected legacy sort to DOM-move untouched right pane B via insertBefore (domAddedIds=${JSON.stringify(legacySnap.domAddedIds)})`,
    )

    // -------------------------------------------------------------------------
    // B. Positive verification with orderDrawnSlotEntries across 1280/1440/2560
    //    (both mid-history scrollTop=640 and bottom-stuck maxScroll, plus col split & swap)
    // -------------------------------------------------------------------------
    const viewports = [
      { w: 1280, h: 800 },
      { w: 1440, h: 900 },
      { w: 2560, h: 1440 },
    ]

    for (const vp of viewports) {
      await cdp('Emulation.setDeviceMetricsOverride', { width: vp.w, height: vp.h, deviceScaleFactor: 2, mobile: false })
      await waitViewportReady(evalJson, vp.w, vp.h, { mobile: false })

      // 1) Row split: Right pane mid-history (scrollTop = 640), Left cycles A -> C (warm) -> D (new) -> C (warm) -> A (new)
      await evalJson(`window.__mountHarness('fixed', { pool: ['A', 'B', 'C'], visible: ['A', 'B'], splitCol: false, theme: 'light' })`)
      await settleFrames()
      await evalJson(`window.__setPaneScroll('B', 640, false)`)
      await settleFrames()

      const transitions = [
        { label: 'A -> C (warm)', pool: ['A', 'B', 'C'], visible: ['C', 'B'] },
        { label: 'C -> D (brand-new, evict A)', pool: ['B', 'C', 'D'], visible: ['D', 'B'] },
        { label: 'D -> C (warm)', pool: ['B', 'C', 'D'], visible: ['C', 'B'] },
        { label: 'C -> A (remount, evict D)', pool: ['B', 'C', 'A'], visible: ['A', 'B'] },
      ]

      let prevPoolSet = new Set(['A', 'B', 'C'])
      for (const tr of transitions) {
        // Clear MutationObserver and scroll counters before EVERY individual switch
        await evalJson(`window.__resetScrollCounts()`)
        await evalJson(`window.__updateHarness(${JSON.stringify({ ...tr, splitCol: false, theme: 'light' })})`)
        await settleFrames()
        const snap = await evalJson(`window.__measureHarness()`)
        const tag = `${vp.w}x${vp.h} mid-history [${tr.label}]`

        // Right pane B untouched: exact scrollTop=640, 0 scroll events
        assert.equal(snap.states.B.scrollTop, 640, `${tag}: Right pane scrollTop jumped to ${snap.states.B.scrollTop}`)
        assert.equal(snap.states.B.scrollEvents, 0, `${tag}: Right pane fired ${snap.states.B.scrollEvents} spurious scroll event(s)`)

        // P2-1: ZERO DOM insertBefore moves on EVERY slot that existed before the switch AND is visible after it
        // (covers both still-visible pane B and promoted warm-pool pane C!)
        for (const visId of tr.visible) {
          if (prevPoolSet.has(visId)) {
            assert.equal(
              snap.domAddedIds.includes(visId),
              false,
              `${tag}: existing visible/promoted pane ${visId} was DOM-moved (domAddedIds=${JSON.stringify(snap.domAddedIds)})`,
            )
          }
        }

        // All visible slots precede all hidden slots in DOM order
        let seenHid = false
        for (const d of snap.domOrder) {
          if (!d.vis) seenHid = true
          else assert.equal(seenHid, false, `${tag}: visible pane ${d.id} appeared after hidden pane in DOM`)
        }

        // Visual CSS Grid geometry: Left (.is-slot-0) is strictly left of Right (.is-slot-1), even when B precedes Left in DOM!
        assert.ok(snap.slot0Rect && snap.slot1Rect, `${tag}: expected both slot rects`)
        assert.ok(snap.slot0Rect.width > 200 && snap.slot1Rect.width > 200, `${tag}: unexpected collapsed pane width`)
        assert.ok(
          snap.slot0Rect.left < snap.slot1Rect.left && snap.slot0Rect.right <= snap.slot1Rect.left + 1,
          `${tag}: CSS Grid failed to place .is-slot-0 left of .is-slot-1: slot0=${JSON.stringify(snap.slot0Rect)} slot1=${JSON.stringify(snap.slot1Rect)}`,
        )

        prevPoolSet = new Set(tr.pool)
      }

      // 2) Row split: Right pane stuck at bottom (scrollTop = maxScroll, stuck = true, away = false)
      const beforeBottom = await evalJson(`window.__measureHarness()`)
      const maxScroll = beforeBottom.states.B.maxScroll
      assert.ok(maxScroll > 1000, `${vp.w}: expected scrollable right pane (maxScroll=${maxScroll})`)
      await evalJson(`window.__setPaneScroll('B', ${maxScroll}, true)`)
      await settleFrames()
      const settledBottom = await evalJson(`window.__measureHarness()`)
      const expectedBottomTop = settledBottom.states.B.scrollTop
      assert.ok(Math.abs(expectedBottomTop - settledBottom.states.B.maxScroll) <= 1, `${vp.w}: expected B at bottom before switch`)
      await evalJson(`window.__resetScrollCounts()`)
      await evalJson(`window.__updateHarness({ pool: ['B', 'C', 'A'], visible: ['C', 'B'], splitCol: false, theme: 'dark' })`)
      await settleFrames()
      const afterBottom = await evalJson(`window.__measureHarness()`)
      assert.equal(afterBottom.states.B.scrollEvents, 0, `${vp.w} bottom-stuck: Right pane fired spurious scroll event`)
      assert.equal(afterBottom.domAddedIds.includes('B'), false, `${vp.w} bottom-stuck: Right pane B was DOM-moved`)
      assert.ok(
        Math.abs(afterBottom.states.B.scrollTop - expectedBottomTop) <= 1,
        `${vp.w} bottom-stuck: Right pane scrollTop jumped from ${expectedBottomTop} to ${afterBottom.states.B.scrollTop}`,
      )
      assert.equal(afterBottom.states.B.stuck, true, `${vp.w} bottom-stuck: Right pane lost stuck=true`)
      assert.equal(afterBottom.states.B.away, false, `${vp.w} bottom-stuck: Right pane spuriously showed Latest pill`)
    }

    // 3) Column split (is-split-col) + Left<->Right split swap at 1440x900
    await cdp('Emulation.setDeviceMetricsOverride', { width: 1440, height: 900, deviceScaleFactor: 2, mobile: false })
    await waitViewportReady(evalJson, 1440, 900, { mobile: false })
    await evalJson(`window.__mountHarness('fixed', { pool: ['A', 'B', 'C'], visible: ['A', 'B'], splitCol: true, theme: 'light' })`)
    await settleFrames()
    await evalJson(`window.__setPaneScroll('A', 480, false)`)
    await evalJson(`window.__setPaneScroll('B', 640, false)`)
    await settleFrames()
    await evalJson(`window.__resetScrollCounts()`)

    // Switch top split tab A -> C (warm): bottom pane B keeps scrollTop=640, 0 scroll events, top visually above bottom
    await evalJson(`window.__updateHarness({ pool: ['A', 'B', 'C'], visible: ['C', 'B'], splitCol: true, theme: 'light' })`)
    await settleFrames()
    const colSnap = await evalJson(`window.__measureHarness()`)
    assert.equal(colSnap.states.B.scrollTop, 640, `col split: bottom pane scrollTop jumped to ${colSnap.states.B.scrollTop}`)
    assert.equal(colSnap.states.B.scrollEvents, 0, `col split: bottom pane fired ${colSnap.states.B.scrollEvents} scroll events`)
    assert.ok(
      colSnap.slot0Rect.top < colSnap.slot1Rect.top && colSnap.slot0Rect.bottom <= colSnap.slot1Rect.top + 1,
      `col split: CSS Grid failed to place .is-slot-0 above .is-slot-1: slot0=${JSON.stringify(colSnap.slot0Rect)} slot1=${JSON.stringify(colSnap.slot1Rect)}`,
    )

    // Swap split slots (A|B -> B|A) in row split: BOTH panes keep exact scrollTop & 0 scroll events,
    // 0 DOM moves, AND visual sides genuinely swap (B gets .is-slot-0 left of A's .is-slot-1)!
    await evalJson(`window.__mountHarness('fixed', { pool: ['A', 'B'], visible: ['A', 'B'], splitCol: false, theme: 'light' })`)
    await settleFrames()
    await evalJson(`window.__setPaneScroll('A', 480, false)`)
    await evalJson(`window.__setPaneScroll('B', 640, false)`)
    await settleFrames()
    await evalJson(`window.__resetScrollCounts()`)
    await evalJson(`window.__updateHarness({ pool: ['A', 'B'], visible: ['B', 'A'], splitCol: false, theme: 'light' })`)
    await settleFrames()
    const swapSnap = await evalJson(`window.__measureHarness()`)
    assert.equal(swapSnap.states.A.scrollTop, 480, `split swap: A scrollTop changed to ${swapSnap.states.A.scrollTop}`)
    assert.equal(swapSnap.states.B.scrollTop, 640, `split swap: B scrollTop changed to ${swapSnap.states.B.scrollTop}`)
    assert.equal(swapSnap.states.A.scrollEvents, 0, `split swap: A fired spurious scroll event`)
    assert.equal(swapSnap.states.B.scrollEvents, 0, `split swap: B fired spurious scroll event`)
    assert.deepEqual(swapSnap.domAddedIds, [], `split swap: expected 0 DOM moves, got ${JSON.stringify(swapSnap.domAddedIds)}`)
    assert.equal(swapSnap.paneRects.B.slot0, true, 'split swap: B must have .is-slot-0')
    assert.equal(swapSnap.paneRects.B.slot1, false, 'split swap: B must not have .is-slot-1')
    assert.equal(swapSnap.paneRects.A.slot1, true, 'split swap: A must have .is-slot-1')
    assert.equal(swapSnap.paneRects.A.slot0, false, 'split swap: A must not have .is-slot-0')
    assert.ok(
      swapSnap.paneRects.B.left < swapSnap.paneRects.A.left &&
        swapSnap.paneRects.B.right <= swapSnap.paneRects.A.left + 1,
      `split swap: B must render strictly left of A: B=${JSON.stringify(swapSnap.paneRects.B)} A=${JSON.stringify(swapSnap.paneRects.A)}`,
    )

    // 4) P1 regression: restoreFocus() after closing a Command Palette that switched the focused split pane
    //    must keep focus inside the focused split group (NEVER jump to the other pane even when it precedes in DOM!)
    //    4a) Left focused: A -> C (C composer enabled), DOM order becomes [B, C, A] -> focus lands on C's composer
    await evalJson(`window.__mountHarness('fixed', { pool: ['A', 'B', 'C'], visible: ['A', 'B'], focusedSlot: 0, splitCol: false, theme: 'light' })`)
    await settleFrames()
    await evalJson(`window.__openMockPaletteFromComposer('A')`)
    await evalJson(`window.__updateHarness({ pool: ['A', 'B', 'C'], visible: ['C', 'B'], focusedSlot: 0, splitCol: false, theme: 'light' })`)
    await settleFrames()
    const domBeforeRestore = await evalJson(`window.__measureHarness()`)
    assert.deepEqual(
      domBeforeRestore.domOrder.map((d) => d.id),
      ['B', 'C', 'A'],
      'P1-4a precondition: DOM order must put unfocused Right pane B before focused Left pane C',
    )
    const focusEnabled = await evalJson(`window.__closeMockPaletteAndRestoreFocus()`)
    assert.equal(
      focusEnabled.activeComposerId,
      'C',
      `P1-4a: restoreFocus must land on focused Left pane C composer, got ${JSON.stringify(focusEnabled)}`,
    )
    assert.equal(
      focusEnabled.focusCaptured.includes('B'),
      false,
      `P1-4a: restoreFocus must NEVER hijack focus into Right pane B: ${JSON.stringify(focusEnabled)}`,
    )

    //    4b) Left focused: A -> C where C's composer is DISABLED (exited tab) while Right pane B's composer is ENABLED
    //        -> focus must land in Left group's .agent-group-bar.is-focused (active tab), NEVER jump to B!
    await evalJson(`window.__mountHarness('fixed', { pool: ['A', 'B', 'C'], visible: ['A', 'B'], focusedSlot: 0, splitCol: false, theme: 'light' })`)
    await settleFrames()
    await evalJson(`window.__openMockPaletteFromComposer('A')`)
    await evalJson(`window.__updateHarness({ pool: ['A', 'B', 'C'], visible: ['C', 'B'], focusedSlot: 0, disabledComposers: ['C'], splitCol: false, theme: 'light' })`)
    await settleFrames()
    const focusDisabled = await evalJson(`window.__closeMockPaletteAndRestoreFocus()`)
    assert.equal(
      focusDisabled.activeBarTab,
      'left',
      `P1-4b: restoreFocus with disabled composer in C must land on Left group active tab, got ${JSON.stringify(focusDisabled)}`,
    )
    assert.equal(
      focusDisabled.activeTag,
      'BUTTON',
      `P1-4b: active tab focus target must be <button class="term-tab-main">, got ${JSON.stringify(focusDisabled)}`,
    )
    assert.equal(
      focusDisabled.activeClass,
      'term-tab-main',
      `P1-4b: active tab focus target must have class term-tab-main, got ${JSON.stringify(focusDisabled)}`,
    )
    assert.equal(
      focusDisabled.inFocusedBar || focusDisabled.inFocusedPane,
      true,
      `P1-4b: focus must remain inside Left focused split group: ${JSON.stringify(focusDisabled)}`,
    )
    assert.equal(
      focusDisabled.focusCaptured.includes('B'),
      false,
      `P1-4b: restoreFocus must NEVER jump into Right pane B when Left pane C composer is disabled: ${JSON.stringify(focusDisabled)}`,
    )

    //    4c) Right focused: B -> D (brand-new), DOM order [A, D, B] -> focus lands on D's composer, never Left pane A
    await evalJson(`window.__mountHarness('fixed', { pool: ['A', 'B'], visible: ['A', 'B'], focusedSlot: 1, splitCol: false, theme: 'light' })`)
    await settleFrames()
    await evalJson(`window.__openMockPaletteFromComposer('B')`)
    await evalJson(`window.__updateHarness({ pool: ['A', 'B', 'D'], visible: ['A', 'D'], focusedSlot: 1, splitCol: false, theme: 'light' })`)
    await settleFrames()
    const focusRight = await evalJson(`window.__closeMockPaletteAndRestoreFocus()`)
    assert.equal(
      focusRight.activeComposerId,
      'D',
      `P1-4c: restoreFocus must land on focused Right pane D composer, got ${JSON.stringify(focusRight)}`,
    )
    assert.equal(
      focusRight.focusCaptured.includes('A'),
      false,
      `P1-4c: restoreFocus must NEVER jump into Left pane A: ${JSON.stringify(focusRight)}`,
    )

    //    4d) Cross-split focus switch via Command Palette ("Focus Other Split Pane"):
    //        Left A is focused (prev = A's composer), Right B is visible. Palette switches focusedSlot: 0 -> 1
    //        while A stays visible on Left and B becomes .is-focused on Right.
    //        restoreFocus(prev, dialogEl) MUST NOT refocus A (which would snap focusedSlot back to 0 via onFocusCapture);
    //        it must land on B's composer, keep focusedSlot === 1, fire 0 focus events on A, and preserve both scrollTops.
    await evalJson(`window.__mountHarness('fixed', { pool: ['A', 'B'], visible: ['A', 'B'], focusedSlot: 0, splitCol: false, theme: 'light' })`)
    await settleFrames()
    await evalJson(`window.__setPaneScroll('A', 480, false)`)
    await evalJson(`window.__setPaneScroll('B', 640, false)`)
    await settleFrames()
    await evalJson(`window.__resetScrollCounts()`)
    await evalJson(`window.__openMockPaletteFromComposer('A')`)
    await evalJson(`window.__updateHarness({ pool: ['A', 'B'], visible: ['A', 'B'], focusedSlot: 1, splitCol: false, theme: 'light' })`)
    await settleFrames()
    const focusCrossSplit = await evalJson(`window.__closeMockPaletteAndRestoreFocus()`)
    await settleFrames()
    const crossSplitSnap = await evalJson(`window.__measureHarness()`)
    assert.equal(
      focusCrossSplit.activeComposerId,
      'B',
      `P1-4d: cross-split palette switch must land focus on Right pane B composer, got ${JSON.stringify(focusCrossSplit)}`,
    )
    assert.equal(
      focusCrossSplit.focusedSlot,
      1,
      `P1-4d: focusedSlot must stay 1 after restoreFocus, got ${JSON.stringify(focusCrossSplit)}`,
    )
    assert.equal(
      focusCrossSplit.focusCaptured.includes('A'),
      false,
      `P1-4d: restoreFocus must fire 0 focus events on unfocused Left pane A: ${JSON.stringify(focusCrossSplit)}`,
    )
    assert.equal(
      crossSplitSnap.states.A.scrollTop,
      480,
      `P1-4d: Left pane A scrollTop reset to ${crossSplitSnap.states.A.scrollTop}`,
    )
    assert.equal(
      crossSplitSnap.states.B.scrollTop,
      640,
      `P1-4d: Right pane B scrollTop reset to ${crossSplitSnap.states.B.scrollTop}`,
    )
    assert.equal(
      crossSplitSnap.states.A.scrollEvents,
      0,
      `P1-4d: Left pane A fired ${crossSplitSnap.states.A.scrollEvents} spurious scroll events`,
    )
    assert.equal(
      crossSplitSnap.states.B.scrollEvents,
      0,
      `P1-4d: Right pane B fired ${crossSplitSnap.states.B.scrollEvents} spurious scroll events`,
    )

    console.log('notion-split-scroll: headless Chromium React 19 <Activity> scroll-preservation + restoreFocus checks (1280/1440/2560 + col split + swap + palette focus) passed')
  } finally {
    try { ws?.close() } catch {}
    await stopProcessGroup(chrome)
    await closeHttpServer(server)
    rmSync(tempDir, { recursive: true, force: true })
  }
}

await runUnitChecks()
const bin = findChromium()
if (!bin) {
  console.log('notion-split-scroll: skipping headless Chrome checks (no Chromium binary found)')
} else {
  await runBrowserChecks(bin)
}
