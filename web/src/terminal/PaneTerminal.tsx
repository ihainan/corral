import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type CSSProperties } from 'react'
import { ClipboardPaste, Copy, SquareTerminal } from 'lucide-react'
import '@xterm/xterm/css/xterm.css'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { Unicode11Addon } from '@xterm/addon-unicode11'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { WebglAddon } from '@xterm/addon-webgl'
import { openTerminalLink } from '../components/AppLink'
import { t } from '../i18n'
import { isActiveTerminalStatus, setLeaveGuardTerminal } from '../leaveGuard'
import { termScheme, usePrefs } from '../prefs'
import { MenuLayer, copyText as copyToClipboard, isCoarse, useToast, type MenuItem } from '../components/ui'
import { modalShown } from '../shown'
import { chromeVars, darkTheme } from './themes'
import type { PanelLive } from './PanelWindow'
import { PanelTouchKeys } from './panelTouchKeys'
import { classifyPaneWsMessage } from './paneWsMsg'
import {
  applyPaneLeaseEvent,
  canTransmitPaneAction,
  describePaneLeaseBanner,
  initialPaneLease,
  isTerminalAutoReplyPayload,
  shouldRequestReadonlyOnConnect,
  type PaneLeaseEvent,
  type PaneLeaseSnapshot,
} from './paneLeasePolicy'
import { handleTerminalCopyShortcut } from './copyShortcut'
import { fitToEdge } from './fit'
import { terminalCtrlEnterBytes } from './sendNowKeys'
import { remeasureTerminalOnFontLoad } from './termFont'
import { createTerminalKeyGate, isTerminalBeforeInput, measurePtyBlankTrim, paneFocusAction, shouldResizePty, type TermDims } from './termViewKeep'

const FONT_STACK = "'JetBrains Mono', 'SFMono-Regular', Menlo, Consolas, 'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei', monospace"
const isMac = /Mac|iPhone|iPad/.test(navigator.platform)

// Keep each binary WS input frame well under the backend's 1 MiB read limit.
const MAX_INPUT_CHUNK = 256 * 1024
const PING_EVERY_MS = 25000
const PONG_TIMEOUT_MS = 12000
const ACK_BATCH_BYTES = 64 * 1024

const PANEL_THEME = {
  ...darkTheme,
  background: '#14161a',
  cursorAccent: '#14161a',
}

// Live single-pane terminal backed by GET /api/sessions/{id}/pane-ws
// (`herdr terminal attach <terminal_id> --takeover`). Multiplexed across
// concurrent viewers with a 5-state single-controller lease and strict
// read-only auto-reply / input / resize isolation.
export function PaneTerminal({
  sid,
  pane,
  agent,
  active,
  visible = true,
  initialReadonly = false,
  live,
  fullAction,
  backToCard,
  onSettled,
  onFallback,
  onInput,
}: {
  sid: string
  pane: string
  agent?: string
  active: boolean
  /** Explicit layout visibility decoupled from keyboard focus `active`. */
  visible?: boolean
  /** Start attached as a passive read-only viewer without stealing control. */
  initialReadonly?: boolean
  live?: PanelLive
  fullAction?: () => void
  backToCard?: () => void
  onSettled: () => void
  onFallback: () => void
  onInput?: () => void
}) {
  const prefs = usePrefs()
  const toast = useToast()
  const currentScheme = termScheme()
  const mainScheme = live?.main ? currentScheme : currentScheme.dark ? currentScheme : null
  const schemeId = mainScheme ? mainScheme.id : ''
  const screenId = useId()
  const hostRef = useRef<HTMLDivElement>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const termRef = useRef<Terminal | null>(null)
  const fitRef = useRef<FitAddon | null>(null)
  const [status, setStatus] = useState<'connecting' | 'open' | 'closed' | 'channels_busy'>('connecting')
  const [leaseState, setLeaseState] = useState<PaneLeaseSnapshot>(() => initialPaneLease(active && visible))
  const [taking, setTaking] = useState(false)
  const [connSeq, setConnSeq] = useState(0)
  const [blankTrim, setBlankTrim] = useState<{ topPx: number; clipHeight?: number }>({ topPx: 0 })
  const [ctxMenu, setCtxMenu] = useState<{ anchor: DOMRect; hasSelection: boolean; canPaste: boolean } | null>(null)

  const leaseRef = useRef<PaneLeaseSnapshot>(leaseState)
  const explicitTakeoverNextRef = useRef(false)

  const dispatchLease = useCallback((ev: PaneLeaseEvent) => {
    const next = applyPaneLeaseEvent(leaseRef.current, ev)
    leaseRef.current = next
    setLeaseState(next)
  }, [])

  const onSettledRef = useRef(onSettled)
  onSettledRef.current = onSettled
  const onFallbackRef = useRef(onFallback)
  onFallbackRef.current = onFallback
  const onInputRef = useRef(onInput)
  onInputRef.current = onInput
  const toastRef = useRef(toast)
  toastRef.current = toast
  const liveRef = useRef(live)
  liveRef.current = live
  const agentRef = useRef(agent)
  agentRef.current = agent
  const activeRef = useRef(active)
  activeRef.current = active
  const visibleRef = useRef(visible)
  visibleRef.current = visible
  const prevActiveRef = useRef(false)
  const prevVisibleRef = useRef(visible)
  const lastSentSizeRef = useRef<TermDims | null>(null)
  const appliedPrefsRef = useRef<{ fontSize: number; optionIsMeta: boolean; schemeId: string } | null>(null)
  const settleTimer = useRef<ReturnType<typeof setTimeout>>(undefined)

  useEffect(() => {
    dispatchLease({ type: 'tab_active', active: active && visible })
  }, [active, visible, dispatchLease])

  const syncFit = useCallback((sendResize: boolean) => {
    if (!visibleRef.current) return
    const el = hostRef.current
    const term = termRef.current
    const fit = fitRef.current
    if (!el || !term || !fit || el.clientWidth <= 0 || el.clientHeight <= 0) return
    try {
      const dims = fit.proposeDimensions()
      if (dims && dims.cols > 0 && dims.rows > 0 && (dims.cols !== term.cols || dims.rows !== term.rows)) {
        term.resize(dims.cols, dims.rows)
      }
      if (sendResize && canTransmitPaneAction(leaseRef.current, 'resize')) {
        const ws = wsRef.current
        const next: TermDims = { cols: term.cols, rows: term.rows }
        if (ws && ws.readyState === WebSocket.OPEN && shouldResizePty(lastSentSizeRef.current, next)) {
          lastSentSizeRef.current = next
          ws.send(JSON.stringify({ t: 'resize', cols: next.cols, rows: next.rows }))
        }
      }
    } catch {
      /* unmounted */
    }
  }, [])

  const scheduleSettle = useCallback(() => {
    clearTimeout(settleTimer.current)
    settleTimer.current = setTimeout(() => onSettledRef.current(), 550)
  }, [])

  const sendBytes = useCallback(
    (s: string) => {
      if (!s) return
      const actionKind = isTerminalAutoReplyPayload(s) ? 'auto_reply' : 'input'
      if (!canTransmitPaneAction(leaseRef.current, actionKind)) return
      const ws = wsRef.current
      if (!ws || ws.readyState !== WebSocket.OPEN) return
      const encoded = new TextEncoder().encode(s)
      for (let off = 0; off < encoded.byteLength; off += MAX_INPUT_CHUNK) {
        ws.send(encoded.subarray(off, Math.min(off + MAX_INPUT_CHUNK, encoded.byteLength)))
      }
      if (actionKind === 'input' && (s.includes('\r') || s.includes('\x1b') || s.includes('\x03') || s.includes('\x7f') || s.includes('\x18\x13') || (s.length === 1 && /^[1-9yYnN ]$/.test(s)))) scheduleSettle()
    },
    [scheduleSettle],
  )
  const sendBytesRef = useRef(sendBytes)
  sendBytesRef.current = sendBytes

  const requestTakeover = useCallback(() => {
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      dispatchLease({ type: 'explicit_reclaim_arm' })
      explicitTakeoverNextRef.current = true
      termRef.current?.reset()
      setConnSeq((n) => n + 1)
      return
    }
    const term = termRef.current
    const cols = term?.cols ?? 80
    const rows = term?.rows ?? 24
    lastSentSizeRef.current = { cols, rows }
    ws.send(JSON.stringify({ t: 'takeover', cols, rows }))
    term?.focus()
  }, [dispatchLease])

  const requestRelease = useCallback(() => {
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) return
    ws.send(JSON.stringify({ t: 'release' }))
  }, [])

  const requestReconnect = useCallback(() => {
    termRef.current?.reset()
    setConnSeq((n) => n + 1)
  }, [])

  useEffect(() => () => clearTimeout(settleTimer.current), [])
  useEffect(() => {
    const token = Symbol('pane-terminal')
    setLeaveGuardTerminal(token, isActiveTerminalStatus(status))
    return () => setLeaveGuardTerminal(token, false)
  }, [status])

  // Mount xterm.js once per (sid, pane) instance.
  useEffect(() => {
    const freshLease = initialPaneLease(activeRef.current && visibleRef.current)
    leaseRef.current = freshLease
    setLeaseState(freshLease)
    const el = hostRef.current
    if (!el) return
    const main = !!liveRef.current?.main
    const mountScheme = termScheme()
    const fontSize = main ? prefs.fontSize : Math.max(11, Math.min(16, prefs.fontSize - 1))
    const term = new Terminal({
      fontFamily: FONT_STACK,
      fontSize,
      lineHeight: 1.25,
      cursorBlink: true,
      scrollback: 3000,
      allowProposedApi: true,
      macOptionIsMeta: prefs.optionIsMeta,
      theme: main || mountScheme.dark ? mountScheme.theme : PANEL_THEME,
      linkHandler: { activate: (e, uri) => openTerminalLink(uri, e) },
    })
    appliedPrefsRef.current = { fontSize, optionIsMeta: prefs.optionIsMeta, schemeId }
    const fit = new FitAddon()
    const uni = new Unicode11Addon()
    const links = new WebLinksAddon((e, uri) => {
      openTerminalLink(uri, e)
    })
    term.loadAddon(fit)
    fitToEdge(fit, term, { anyPointer: !main })
    term.loadAddon(uni)
    term.loadAddon(links)
    term.unicode.activeVersion = '11'
    term.open(el)
    let gl: WebglAddon | null = null
    if (main && prefs.webgl) {
      try {
        gl = new WebglAddon()
        gl.onContextLoss(() => {
          gl?.dispose()
          gl = null
        })
        term.loadAddon(gl)
      } catch {
        gl = null
      }
    }

    const keyGate = createTerminalKeyGate()
    term.attachCustomKeyEventHandler((e) => {
      if (
        handleTerminalCopyShortcut(e, {
          isMac,
          term,
          copy: copyToClipboard,
          onResult: (ok) => toastRef.current(ok ? t('common.copied') : t('term.remoteCopyFailed'), !ok),
          stopPropagation: true,
        })
      ) {
        return false
      }
      if (e.type === 'keydown' && liveRef.current && e.key === 'F6' && !e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey) {
        e.preventDefault()
        e.stopPropagation()
        if (liveRef.current.onLeave) liveRef.current.onLeave()
        else el.closest('.convo-panelwin')?.querySelector<HTMLElement>('.convo-panelwin-head button')?.focus()
        return false
      }
      // Strictly block all keyboard input in non-controller states (readonly/replaced/connecting/closed).
      if (!canTransmitPaneAction(leaseRef.current, 'input')) {
        return false
      }
      if (e.type === 'keydown' && !e.isComposing) {
        const sendNowBytes = terminalCtrlEnterBytes({
          key: e.key,
          ctrlKey: e.ctrlKey,
          altKey: e.altKey,
          metaKey: e.metaKey,
          shiftKey: e.shiftKey,
          keysApart: null,
          claudeFocused: agentRef.current === 'claude',
        })
        if (sendNowBytes) {
          e.preventDefault()
          e.stopPropagation()
          onInputRef.current?.()
          sendBytesRef.current(sendNowBytes)
          return false
        }
      }
      if (e.type === 'keydown' && e.key === 'Enter' && e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey) {
        e.preventDefault()
        e.stopPropagation()
        onInputRef.current?.()
        sendBytesRef.current('\x1b\r')
        return false
      }
      keyGate.arm(e)
      return true
    })

    const dataSub = term.onData((data) => {
      if (!data) return
      const isAuto = isTerminalAutoReplyPayload(data)
      if (!canTransmitPaneAction(leaseRef.current, isAuto ? 'auto_reply' : 'input')) {
        keyGate.reset()
        return
      }
      if (keyGate.consume()) onInputRef.current?.()
      sendBytesRef.current(data)
    })
    // Embedded pane terminals never allow remote OSC 52 clipboard reads or writes,
    // and suppress OSC 4/10/11/12 colour queries whenever this viewer is not the active controller.
    const osc52Sub = term.parser.registerOscHandler(52, () => true)
    const blockColorQueryIfReadonly = () => !canTransmitPaneAction(leaseRef.current, 'auto_reply')
    const osc4Sub = term.parser.registerOscHandler(4, blockColorQueryIfReadonly)
    const osc10Sub = term.parser.registerOscHandler(10, blockColorQueryIfReadonly)
    const osc11Sub = term.parser.registerOscHandler(11, blockColorQueryIfReadonly)
    const osc12Sub = term.parser.registerOscHandler(12, blockColorQueryIfReadonly)

    const ta = term.textarea
    const onFocus = () => setTaking(true)
    const onBlur = () => setTaking(false)
    const onPaste = (ev: ClipboardEvent) => {
      if (!canTransmitPaneAction(leaseRef.current, 'input')) {
        ev.preventDefault()
        ev.stopPropagation()
        return
      }
      onInputRef.current?.()
    }
    const onCompositionEnd = (e: CompositionEvent) => {
      if (!canTransmitPaneAction(leaseRef.current, 'input')) return
      if (e.data) onInputRef.current?.()
    }
    const onBeforeInput = (e: InputEvent) => {
      if (!canTransmitPaneAction(leaseRef.current, 'input')) {
        e.preventDefault()
        return
      }
      if (isTerminalBeforeInput(e)) onInputRef.current?.()
    }
    ta?.addEventListener('focus', onFocus)
    ta?.addEventListener('blur', onBlur)
    ta?.addEventListener('paste', onPaste)
    ta?.addEventListener('compositionend', onCompositionEnd)
    ta?.addEventListener('beforeinput', onBeforeInput)

    termRef.current = term
    fitRef.current = fit
    setBlankTrim({ topPx: 0 })
    const updateBlankTrim = () => {
      if (liveRef.current?.main) return
      const tRef = termRef.current
      const host = hostRef.current
      if (!tRef || !host || host.clientHeight <= 0) return
      // eslint-disable-next-line @typescript-eslint/no-explicit-any
      const cellH: number | undefined = (tRef as any)._core?._renderService?.dimensions?.css?.cell?.height
      if (!cellH || cellH <= 0) return
      const { topRows, bottomRows } = measurePtyBlankTrim(tRef.buffer?.active, tRef.rows)
      const topPx = Math.floor(topRows * cellH)
      const botPx = Math.floor(bottomRows * cellH)
      const minH = Math.min(host.clientHeight, Math.ceil(cellH * 4))
      const clipHeight = topPx > 0 || botPx > 0 ? Math.max(minH, Math.round(host.clientHeight - topPx - botPx)) : undefined
      setBlankTrim((prev) => (prev.topPx === topPx && prev.clipHeight === clipHeight ? prev : { topPx, clipHeight }))
    }
    const writeParsedSub = !main ? term.onWriteParsed?.(updateBlankTrim) : undefined
    const scrollSub = !main ? term.onScroll?.(updateBlankTrim) : undefined
    const cursorSub = !main ? term.onCursorMove?.(updateBlankTrim) : undefined
    const resizeSub = !main ? term.onResize?.(updateBlankTrim) : undefined
    syncFit(false)
    const stopFontWatch = remeasureTerminalOnFontLoad(
      term,
      FONT_STACK,
      fontSize,
      () => termRef.current === term,
      () => {
        syncFit(true)
        updateBlankTrim()
      },
    )

    const act = paneFocusAction({
      active: activeRef.current && visibleRef.current,
      wasActive: false,
      coarse: isCoarse(),
      isLive: !!liveRef.current,
      isMain: main,
      modalOpen: modalShown(),
      hasFocus: !!ta && document.activeElement === ta,
    })
    prevActiveRef.current = activeRef.current && visibleRef.current
    prevVisibleRef.current = visibleRef.current
    if (act === 'focus' && canTransmitPaneAction(leaseRef.current, 'input')) term.focus()

    let fitTimer: ReturnType<typeof setTimeout> | undefined
    const ro = new ResizeObserver(() => {
      if (!visibleRef.current) return
      clearTimeout(fitTimer)
      fitTimer = setTimeout(() => {
        if (!visibleRef.current) return
        syncFit(true)
      }, 40)
    })
    ro.observe(el)

    return () => {
      stopFontWatch()
      clearTimeout(fitTimer)
      ro.disconnect()
      writeParsedSub?.dispose()
      scrollSub?.dispose()
      cursorSub?.dispose()
      resizeSub?.dispose()
      keyGate.reset()
      dataSub.dispose()
      osc52Sub.dispose()
      osc4Sub.dispose()
      osc10Sub.dispose()
      osc11Sub.dispose()
      osc12Sub.dispose()
      ta?.removeEventListener('focus', onFocus)
      ta?.removeEventListener('blur', onBlur)
      ta?.removeEventListener('paste', onPaste)
      ta?.removeEventListener('compositionend', onCompositionEnd)
      ta?.removeEventListener('beforeinput', onBeforeInput)
      gl?.dispose()
      gl = null
      term.dispose()
      termRef.current = null
      fitRef.current = null
      appliedPrefsRef.current = null
      prevActiveRef.current = false
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sid, pane])

  // Compensate with a synchronous fit whenever layout visibility transitions
  // from hidden -> visible, completely independent of keyboard focus `active`.
  useLayoutEffect(() => {
    const wasVisible = prevVisibleRef.current
    prevVisibleRef.current = visible
    if (!wasVisible && visible) {
      syncFit(true)
    }
  }, [visible, syncFit])

  // Switch keyboard focus synchronously when focusable active state toggles.
  useLayoutEffect(() => {
    const term = termRef.current
    if (!term) return
    const focusActive = active && visible
    const wasActive = prevActiveRef.current
    prevActiveRef.current = focusActive
    const act = paneFocusAction({
      active: focusActive,
      wasActive,
      coarse: isCoarse(),
      isLive: !!liveRef.current,
      isMain: !!liveRef.current?.main,
      modalOpen: modalShown(),
      hasFocus: !!term.textarea && document.activeElement === term.textarea,
    })
    if (act === 'focus' && canTransmitPaneAction(leaseRef.current, 'input')) term.focus()
    else if (act === 'blur') term.blur()
  }, [active, visible])

  // Keep font size and Option-as-Meta synced with user preferences.
  useEffect(() => {
    const term = termRef.current
    if (!term) return
    const main = !!liveRef.current?.main
    const fontSize = main ? prefs.fontSize : Math.max(11, Math.min(16, prefs.fontSize - 1))
    const prev = appliedPrefsRef.current
    if (prev && prev.fontSize === fontSize && prev.optionIsMeta === prefs.optionIsMeta && prev.schemeId === schemeId) return
    appliedPrefsRef.current = { fontSize, optionIsMeta: prefs.optionIsMeta, schemeId }
    term.options.fontSize = fontSize
    term.options.macOptionIsMeta = prefs.optionIsMeta
    const nextScheme = termScheme()
    term.options.theme = main || nextScheme.dark ? nextScheme.theme : PANEL_THEME
    syncFit(true)
  }, [prefs.fontSize, prefs.optionIsMeta, schemeId, syncFit])

  // Open WebSocket stream to /api/sessions/{id}/pane-ws.
  useEffect(() => {
    let alive = true
    let opened = false
    let gotOutput = false
    let receivedBytes = 0
    let fellBack = false
    let terminalError = false
    let ackPending = 0
    let pongTimer: ReturnType<typeof setTimeout> | undefined
    let openFallbackTimer: ReturnType<typeof setTimeout> | undefined
    setStatus('connecting')
    dispatchLease({ type: 'connecting' })

    const el = hostRef.current
    if (el && el.clientWidth > 0 && el.clientHeight > 0) {
      syncFit(false)
    }
    const term = termRef.current
    const cols = term?.cols ?? 80
    const rows = term?.rows ?? 24
    lastSentSizeRef.current = { cols, rows }
    const wantTakeoverNow = explicitTakeoverNextRef.current
    explicitTakeoverNextRef.current = false
    const readonlyConnect = !wantTakeoverNow && shouldRequestReadonlyOnConnect({
      initialReadonly,
      priorSnapshot: leaseRef.current,
    })
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
    const url =
      `${proto}//${location.host}/api/sessions/${encodeURIComponent(sid)}/pane-ws` +
      `?pane=${encodeURIComponent(pane)}&cols=${cols}&rows=${rows}` +
      (readonlyConnect ? '&readonly=1' : '')
    const ws = new WebSocket(url)
    ws.binaryType = 'arraybuffer'
    wsRef.current = ws

    const clearPong = () => {
      clearTimeout(pongTimer)
      pongTimer = undefined
    }
    const clearOpenFallback = () => {
      clearTimeout(openFallbackTimer)
      openFallbackTimer = undefined
    }

    const flushAck = (force = false) => {
      if (ackPending <= 0 || ws.readyState !== WebSocket.OPEN) return
      if (!force && ackPending < ACK_BATCH_BYTES) return
      const n = ackPending
      ackPending = 0
      ws.send(JSON.stringify({ t: 'ack', n }))
    }

    const triggerFallback = () => {
      if (!alive || fellBack) return
      fellBack = true
      onFallbackRef.current()
    }

    const ping = setInterval(() => {
      if (ws.readyState !== WebSocket.OPEN) return
      ws.send(JSON.stringify({ t: 'ping' }))
      clearPong()
      pongTimer = setTimeout(() => {
        if (!alive) return
        setStatus('closed')
        dispatchLease({ type: 'closed' })
        try {
          ws.close()
        } catch {
          /* ignore */
        }
      }, PONG_TIMEOUT_MS)
    }, PING_EVERY_MS)

    ws.onopen = () => {
      if (!alive) return
      opened = true
      if (!liveRef.current?.main) {
        gotOutput = true
        setStatus('open')
      } else {
        openFallbackTimer = setTimeout(() => {
          if (!alive || gotOutput || ws.readyState !== WebSocket.OPEN) return
          gotOutput = true
          setStatus('open')
        }, 1500)
      }
      if (wantTakeoverNow) {
        ws.send(JSON.stringify({ t: 'takeover', cols, rows }))
      }
      syncFit(true)
    }

    ws.onmessage = (ev) => {
      if (!alive) return
      clearPong()
      if (ev.data instanceof ArrayBuffer) {
        const bytes = new Uint8Array(ev.data)
        const len = bytes.byteLength
        receivedBytes += len
        if (!gotOutput && len > 0) {
          gotOutput = true
          clearOpenFallback()
          setStatus('open')
        }
        const tRef = termRef.current
        if (tRef) {
          tRef.write(bytes, () => {
            if (!alive) return
            ackPending += len
            flushAck(len >= ACK_BATCH_BYTES || ackPending >= ACK_BATCH_BYTES)
          })
          if (len < ACK_BATCH_BYTES) {
            setTimeout(() => alive && flushAck(true), 50)
          }
        } else {
          ackPending += len
          flushAck(true)
        }
        return
      }
      if (typeof ev.data === 'string') {
        const evKind = classifyPaneWsMessage(ev.data, receivedBytes)
        if (evKind.kind === 'lease') {
          dispatchLease({ type: 'lease', state: evKind.state, hasController: evKind.hasController })
          if (evKind.state === 'control') {
            setTimeout(() => alive && syncFit(true), 0)
          }
          return
        }
        if (evKind.kind === 'replay_start') {
          dispatchLease({ type: 'replay_start' })
          return
        }
        if (evKind.kind === 'replay_end') {
          const tRef = termRef.current
          if (tRef) {
            tRef.write('', () => alive && dispatchLease({ type: 'replay_end' }))
          } else {
            dispatchLease({ type: 'replay_end' })
          }
          return
        }
        if (evKind.kind === 'channels_busy') {
          terminalError = true
          setStatus('channels_busy')
          dispatchLease({ type: 'closed' })
          return
        }
        if (evKind.kind === 'fallback') {
          triggerFallback()
          return
        }
        if (evKind.kind === 'closed') {
          setStatus('closed')
          dispatchLease({ type: 'closed' })
          onSettledRef.current()
        }
      }
    }

    ws.onerror = () => {
      if (!alive) return
      if (!opened && !terminalError) triggerFallback()
    }

    ws.onclose = () => {
      if (!alive) return
      clearPong()
      if (terminalError) return
      if (!opened) {
        triggerFallback()
        return
      }
      if (!fellBack) {
        setStatus('closed')
        dispatchLease({ type: 'closed' })
      }
    }

    return () => {
      alive = false
      clearInterval(ping)
      clearPong()
      clearOpenFallback()
      lastSentSizeRef.current = null
      if (wsRef.current === ws) wsRef.current = null
      try {
        ws.close()
      } catch {
        /* ignore */
      }
    }
  }, [sid, pane, connSeq, initialReadonly, syncFit, dispatchLease])

  const who = live?.who || t('panel.whoTerminal')
  const keyBar = isCoarse()
  const leaseBanner = describePaneLeaseBanner(leaseState)
  const canTypeNow = leaseState.lease === 'control'

  const onLeaseAction = () => {
    if (leaseBanner.action === 'takeover' || leaseBanner.action === 'reclaim') requestTakeover()
    else if (leaseBanner.action === 'release') requestRelease()
    else if (leaseBanner.action === 'reconnect') requestReconnect()
  }

  return (
    <div className={'convo-panelwin' + (live?.main ? ' is-main' : '')} role="group" aria-label={t(live ? 'panel.liveTitle' : 'panel.title')}>
      {!live?.main && (!live?.bare || backToCard) && (
      <div className={'convo-panelwin-head' + (live ? ' is-live' : '')}>
        {!live && <span className="convo-panelwin-title">{t('panel.title')}</span>}
        {!isCoarse() && !live?.bare && <span className="convo-panelwin-hint">{t(live ? 'panel.liveHint' : 'panel.hint')}</span>}
        <div className="convo-panelwin-head-acts">
          {backToCard && (
            <button type="button" className="link-btn convo-panelwin-close" onClick={backToCard}>
              {t('notice.backToCard')}
            </button>
          )}
          {fullAction && !live?.bare && (
            <button type="button" className="link-btn convo-panelwin-close" onClick={fullAction}>
              {t('panel.full')}
            </button>
          )}
          {live ? (
            live.onClose && (
              <button type="button" className="link-btn convo-panelwin-close" onClick={live.onClose}>
                {t('common.close')}
              </button>
            )
          ) : (
            <button
              type="button"
              className="link-btn convo-panelwin-close"
              onClick={() => {
                onInputRef.current?.()
                sendBytes('\x1b')
              }}
            >
              {t('agents.closeDialog')}
            </button>
          )}
        </div>
      </div>
      )}
      <div className={'convo-pane-lease-bar is-' + leaseBanner.tone} role="status" aria-live="polite">
        <span className="convo-pane-lease-dot" aria-hidden="true" />
        <span className="convo-pane-lease-text">{t(leaseBanner.labelKey)}</span>
        {leaseBanner.action && leaseBanner.actionKey && (
          <button type="button" className="link-btn convo-pane-lease-act" onClick={onLeaseAction}>
            {t(leaseBanner.actionKey)}
          </button>
        )}
      </div>
      {live?.note && <p className="convo-panelwin-note">{live.note}</p>}
      {live && !live.main && taking && canTypeNow && !isCoarse() && (
        <div className="convo-panelwin-taking" id={screenId + '-taking'}>
          <span>{t('panel.taking', { who })}</span>
          {live.onComposer && (
            <button
              type="button"
              className="link-btn"
              onMouseDown={(e) => e.preventDefault()}
              onClick={live.onComposer}
            >
              {t('panel.toComposer')}
            </button>
          )}
        </div>
      )}
      {/* (Ground in the terminal's own background so padding and sub-cell margins never show a contrasting strip.) */}
      <div className="convo-pty-wrap" style={mainScheme ? { background: mainScheme.theme.background } : undefined}>
        <div
          className="convo-pty-clip"
          style={!live?.main && blankTrim.clipHeight ? { height: `${blankTrim.clipHeight}px` } : undefined}
        >
          <div
            ref={hostRef}
            className="convo-pty-term"
            style={!live?.main && blankTrim.topPx ? { marginTop: `-${blankTrim.topPx}px` } : undefined}
            onMouseDown={() => canTypeNow && termRef.current?.focus()}
            onContextMenu={(e) => {
              if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
              if (isCoarse()) return
              e.preventDefault()
              e.stopPropagation()
              setCtxMenu({
                anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                hasSelection: Boolean(termRef.current?.hasSelection()),
                canPaste: status === 'open' && canTransmitPaneAction(leaseRef.current, 'input'),
              })
            }}
            onKeyDown={(e) => {
              if (e.key === 'Escape') e.stopPropagation()
            }}
          />
        </div>
        {live?.main && status !== 'open' && (
          <div className="convo-pty-bar is-overlay" role="status">
            <span>{t(status === 'connecting' ? 'panel.ptyConnecting' : status === 'channels_busy' ? 'panel.ptyChannelsBusy' : 'panel.ptyClosed')}</span>
            {(status === 'closed' || status === 'channels_busy') && (
              <button
                type="button"
                className="link-btn"
                onClick={requestReconnect}
              >
                {t('panel.ptyReconnect')}
              </button>
            )}
          </div>
        )}
      </div>
      {!live?.main && status !== 'open' && (
        <div className="convo-pty-bar" role="status">
          <span>{t(status === 'connecting' ? 'panel.ptyConnecting' : status === 'channels_busy' ? 'panel.ptyChannelsBusy' : 'panel.ptyClosed')}</span>
          {(status === 'closed' || status === 'channels_busy') && (
            <button
              type="button"
              className="link-btn"
              onClick={requestReconnect}
            >
              {t('panel.ptyReconnect')}
            </button>
          )}
        </div>
      )}
      {keyBar && canTypeNow && (
        <PanelTouchKeys
          who={who}
          dark={mainScheme ? mainScheme.dark : true}
          chromeStyle={mainScheme ? (chromeVars(mainScheme) as CSSProperties) : undefined}
          onPress={(_k, seq) => {
            onInputRef.current?.()
            sendBytes(seq)
          }}
        />
      )}
      {ctxMenu && (
        <MenuLayer
          label={who}
          heading={who}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => termRef.current?.textarea ?? hostRef.current}
          items={[
            {
              label: t('common.copy'),
              icon: <Copy size={16} />,
              disabled: !ctxMenu.hasSelection,
              onSelect: () => {
                const term = termRef.current
                const sel = term?.hasSelection() ? term.getSelection() : ''
                if (!sel) return
                void copyToClipboard(sel).then((ok) => {
                  toastRef.current(ok ? t('common.copied') : t('term.remoteCopyFailed'), !ok)
                  term?.clearSelection()
                  if (canTransmitPaneAction(leaseRef.current, 'input')) term?.focus()
                })
              },
            },
            {
              label: t('term.paste'),
              icon: <ClipboardPaste size={16} />,
              disabled: !ctxMenu.canPaste,
              onSelect: () => {
                if (!navigator.clipboard?.readText) {
                  toastRef.current(t('term.pasteFailed'), true)
                  return
                }
                void navigator.clipboard
                  .readText()
                  .then((text) => {
                    if (!text) return
                    if (!canTransmitPaneAction(leaseRef.current, 'input')) return
                    const term = termRef.current
                    if (!term) return
                    onInputRef.current?.()
                    term.paste(text)
                    term.focus()
                  })
                  .catch(() => {
                    toastRef.current(t('term.pasteFailed'), true)
                  })
              },
            },
            fullAction || live?.onFull
              ? {
                  label: t('convo.openTerminal'),
                  icon: <SquareTerminal size={16} />,
                  separator: true,
                  onSelect: () => {
                    const goFull = fullAction ?? live?.onFull
                    goFull?.()
                  },
                }
              : null,
          ].filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </div>
  )
}
