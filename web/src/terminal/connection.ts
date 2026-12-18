// TermConnection keeps a browser attached to a gateway session across drops.
//
// The gateway numbers every output byte. We remember how far we have taken in
// and ask to resume from there; the gateway either continues exactly or tells
// us to reset and replays what it still has. Phones suspend background tabs
// within seconds, so reconnecting is the normal path, not an edge case.

import { allowLeave, isActiveTerminalStatus, setLeaveGuardTerminal } from '../leaveGuard'
import { clearUserStorage, setStorageUser } from '../storage'

export type Status = 'connecting' | 'open' | 'reconnecting' | 'offline' | 'ended' | 'gone' | 'full' | 'revoked'

export interface HostReconnectState {
  attempt: number
  nextRetryAt: number // unix ms (0 while an attempt is in flight)
  reason?: string
}

export interface EndInfo {
  state: 'exited' | 'lost' | 'closed'
  code: number
  reason: string
  reasonCode?: string
}

export type InputRejectedReason = 'reconnecting' | 'stale_generation' | 'pane_changed' | 'write_failed' | 'unknown'

const ENDED_STATES = new Set(['exited', 'lost', 'closed'])
const KNOWN_INPUT_REJECTED_REASONS = new Set(['reconnecting', 'stale_generation', 'pane_changed', 'write_failed'])

function paneTargetFromMeta(m: Record<string, any>): string | undefined {
  if (m.t === 'herdr') {
    if (m.lost || typeof m.focused_pane !== 'string' || !m.focused_pane) return ''
    return 'herdr:' + (typeof m.session === 'string' ? m.session : '') + ':' + m.focused_pane
  }
  if (m.t === 'tmux') {
    if (m.lost || typeof m.focused_pane !== 'string' || !m.focused_pane) return ''
    const sid = typeof m.session_id === 'string' && m.session_id ? m.session_id : typeof m.session === 'string' ? m.session : ''
    return 'tmux:' + (typeof m.server_pid === 'string' ? m.server_pid : '') + ':' + (typeof m.socket_path === 'string' ? m.socket_path : '') + ':' + sid + ':' + m.focused_pane
  }
  if (m.t === 'meta' && m.persistence === 'none') {
    return 'none'
  }
  return undefined
}

function bytesToBase64(bytes: Uint8Array): string {
  let bin = ''
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i])
  return btoa(bin)
}

function warnMalformedWs(detail: string) {
  const isDev = typeof import.meta !== 'undefined' && Boolean((import.meta as { env?: { DEV?: boolean } }).env?.DEV)
  if (isDev && typeof console !== 'undefined' && typeof console.warn === 'function') {
    console.warn(`[TermConnection] ignored malformed ws message: ${detail}`)
  }
}

export interface InputRejectedDetail {
  reason: InputRejectedReason
  unsent?: string
  unsentBytes?: number
  fgRejected?: boolean
}

export interface Handlers {
  // modes: output to write after clearing, before the backlog (the terminal
  // modes set by output the backlog no longer holds).
  onReset(modes: string): boolean // false: could not be taken in (terminal overloaded)
  // Return false if the data could not be taken in (terminal overloaded); the
  // connection then resumes from the start of this chunk.
  // backlog is true for replayed output sent before the "live" marker.
  onData(data: Uint8Array, backlog: boolean): boolean
  onStatus(s: Status): void
  onEnd(info: EndInfo): void
  onHostReconnect?(info: HostReconnectState | null): void
  onLatency(ms: number): void
  onMeta?(m: any): void // side information such as herdr state
  // The terminal's size, and whether this window set it. Notes older than
  // this window's latest size request are left out (they predate it).
  onSize?(cols: number, rows: number, own: boolean): void
  onLive?(): void // the replayed backlog has been delivered
  onHello?(version: string, instance: string, fgInputSeq?: number): void // a new socket was accepted (by a gateway of this version and run); state from the old one is stale
  onInputSent?(data: Uint8Array): void // terminal input bytes were written to the WebSocket
  onDropped?(): void // input typed while disconnected was discarded (too much, or too old)
  onInputRejected?(reason: InputRejectedReason, detail?: InputRejectedDetail): void // input was not sent because the host transport dropped, switched generations, or failed
  // Called when repeated initial WebSocket handshakes fail while regular HTTP
  // requests to the gateway still succeed (typical of a reverse proxy missing
  // WebSocket Upgrade headers), and cleared once a connection succeeds.
  onWsHandshakeFailed?(failed: boolean): void
}

export type SendResult = 'sent' | 'queued' | 'dropped' | 'reconnecting'

const PING_EVERY = 15_000
const PONG_TIMEOUT = 8_000
const QUEUE_MAX_BYTES = 8 << 10
const QUEUE_MAX_AGE = 10_000
const FRAME_MAX = 256 << 10 // the gateway accepts messages up to 1 MiB; stay well below

export const WS_HANDSHAKE_WARN_THRESHOLD = 3

// The largest size the gateway accepts; larger windows report this.
export const MAX_COLS = 1000
export const MAX_ROWS = 500
export const clampSize = (cols: number, rows: number) => ({ cols: Math.min(cols, MAX_COLS), rows: Math.min(rows, MAX_ROWS) })

export class TermConnection {
  private ws: WebSocket | null = null
  private gen = 0 // increases with every socket; callbacks from older sockets are ignored
  private offset: number | null = null // next byte we expect; null until the first hello
  private epoch: string | null = null // buffer incarnation token from server hello; changes on restart even if session ID is preserved
  private attempt = 0
  private timer: number | undefined
  private pingTimer: number | undefined
  private pongDeadline: number | undefined
  private closed = false
  private ended = false
  private hostReconnecting = false
  private connGen: number | null = null // SSH transport generation last seen from the gateway
  // Canonical foreground pane/session target last reported by the gateway:
  // null = server did not advertise pane tracking; "" = mux pane unknown/lost;
  // "none" = plain shell; "herdr:..." / "tmux:..." = specific active pane.
  private paneTarget: string | null = null
  // Input typed while disconnected, with the output position, buffer epoch, SSH generation, and active pane it was typed at.
  private queue: { at: number; data: Uint8Array<ArrayBuffer>; offset: number | null; epoch: string | null; connGen: number | null; paneTarget: string | null }[] = []
  private size: { cols: number; rows: number } | null = null
  private backlog = false
  private full = false
  private handshakeFails = 0
  private httpReachable = false
  private wsProxyWarned = false
  private sizeSeq = 0 // this socket's size requests so far
  // Takeovers not known to have reached the gateway: one asked for but not
  // sent yet (not connected), and one sent as request number takeSeq on the
  // current socket and not answered yet (the socket may have lost it). Either
  // is sent again on the next socket.
  private takeUnsent = false
  private takeSeq = 0
  // Names this window to the gateway on every connection, so a reconnect
  // is the same viewer (still in charge of the size if it was).
  private viewer = Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(36).padStart(2, '0')).join('')
  opens = 0 // counts accepted sockets; input held elsewhere checks it did not change
  status: Status = 'connecting'
  private leaveToken = Symbol('term-connection')

  // watch: a read-only connection of someone the owner let watch. It sends
  // nothing but pings: no input, no sizes, no visibility.
  constructor(private id: string, private h: Handlers, private watch = false) {
    setLeaveGuardTerminal(this.leaveToken, isActiveTerminalStatus(this.status))
    window.addEventListener('online', this.onOnline)
    window.addEventListener('offline', this.onOffline)
    document.addEventListener('visibilitychange', this.onVisible)
    this.open()
  }

  // Whether this window shows the terminal (a tab in the back does not): with
  // the page being visible, that is someone looking, and the gateway does not
  // notify about a session someone looks at.
  private shown = true
  private looking = () => this.shown && document.visibilityState === 'visible'
  setShown(v: boolean) {
    if (v === this.shown) return
    this.shown = v
    if (this.isOpen() && !this.watch) this.ws!.send(JSON.stringify({ t: 'visible', v: this.looking() }))
  }

  dispose() {
    this.closed = true
    setLeaveGuardTerminal(this.leaveToken, false)
    window.removeEventListener('online', this.onOnline)
    window.removeEventListener('offline', this.onOffline)
    document.removeEventListener('visibilitychange', this.onVisible)
    clearTimeout(this.timer)
    this.drop()
  }

  isOpen() {
    return this.status === 'open' && this.ws?.readyState === WebSocket.OPEN
  }

  isHostReconnecting() {
    return this.hostReconnecting
  }

  // True when this connection is an active owner session running in an
  // unpersisted plain shell (no herdr/tmux): reloading would drop the PTY.
  isPlainShell() {
    return !this.watch && !this.closed && this.paneTarget === 'none' && isActiveTerminalStatus(this.status)
  }

  // goesAtOnce: input sent now would go out at once (not held, not dropped).
  goesAtOnce() {
    return !this.watch && !this.full && !this.hostReconnecting && this.isOpen() && this.queue.length === 0
  }

  private previewBytes(chunks: Uint8Array[]): { unsent: string; unsentBytes: number } {
    let total = 0
    for (const c of chunks) total += c.length
    const cap = Math.min(total, 512)
    const buf = new Uint8Array(cap)
    let off = 0
    for (const c of chunks) {
      if (off >= cap) break
      const take = Math.min(c.length, cap - off)
      buf.set(c.subarray(0, take), off)
      off += take
    }
    return { unsent: new TextDecoder().decode(buf), unsentBytes: total }
  }

  private hasPaneMismatch(): boolean {
    return this.queue.some((q) => {
      if (q.paneTarget === null && this.paneTarget === null) return false
      if (!q.paneTarget || !this.paneTarget) return true
      return q.paneTarget !== this.paneTarget
    })
  }

  private discardQueueForReconnect(reason: InputRejectedReason) {
    if (this.queue.length === 0) return
    const { unsent, unsentBytes } = this.previewBytes(this.queue.map((q) => q.data))
    this.queue = []
    this.h.onDropped?.()
    this.h.onInputRejected?.(reason, { reason, unsent, unsentBytes })
  }

  // send delivers keyboard input. While the browser-to-gateway socket is
  // reconnecting, a little input is held for a few seconds; while the gateway
  // is reconnecting to the host, input is rejected immediately (never queued
  // or replayed) so the user sees it was not sent.
  send(data: string | Uint8Array): SendResult {
    const bytes = typeof data === 'string' ? new TextEncoder().encode(data) : ownBuffer(data)
    if (this.watch) return 'dropped'
    if (this.hostReconnecting) {
      const { unsent, unsentBytes } = this.previewBytes([bytes])
      this.h.onInputRejected?.('reconnecting', { reason: 'reconnecting', unsent, unsentBytes })
      return 'reconnecting'
    }
    if (typeof data === 'string') this.noteText(data)
    if (this.full) {
      this.h.onDropped?.()
      return 'dropped'
    }
    // Behind input still waiting (the socket is back but not yet confirmed), it waits too.
    if (this.isOpen() && this.queue.length === 0) {
      for (let i = 0; i < bytes.length; i += FRAME_MAX) {
        const chunk = bytes.subarray(i, i + FRAME_MAX)
        this.ws!.send(chunk)
        this.h.onInputSent?.(chunk)
      }
      return 'sent'
    }
    const now = Date.now()
    const before = this.queue.length
    this.queue = this.queue.filter((q) => now - q.at < QUEUE_MAX_AGE)
    if (this.queue.length < before) this.h.onDropped?.()
    const queued = this.queue.reduce((n, q) => n + q.data.length, 0)
    if (queued + bytes.length > QUEUE_MAX_BYTES) {
      this.h.onDropped?.()
      return 'dropped'
    }
    this.queue.push({ at: now, data: bytes, offset: this.offset, epoch: this.epoch, connGen: this.connGen, paneTarget: this.paneTarget })
    return 'queued'
  }

  // sendNow sends at once, or not at all (false) when the connection is not
  // usable now or earlier input still waits; nothing is queued.
  sendNow(data: string): boolean {
    if (this.hostReconnecting) {
      const bytes = new TextEncoder().encode(data)
      const { unsent, unsentBytes } = this.previewBytes([bytes])
      this.h.onInputRejected?.('reconnecting', { reason: 'reconnecting', unsent, unsentBytes })
      return false
    }
    if (this.watch || !this.isOpen() || this.queue.length > 0) return false
    this.noteText(data)
    const bytes = new TextEncoder().encode(data)
    for (let i = 0; i < bytes.length; i += FRAME_MAX) {
      const chunk = bytes.subarray(i, i + FRAME_MAX)
      this.ws!.send(chunk)
      this.h.onInputSent?.(chunk)
    }
    return true
  }

  // Whether the input sent last ended a line that ended in Chinese (or
  // Japanese, Korean, full-width punctuation): input methods that space such
  // text from Latin letters then put a space before what comes next, on the
  // new line (see the terminal's onData). Keys and other sequences that type
  // nothing leave it as it is.
  newLineAfterCJK = false
  private lastCJK = false
  private noteText(data: string) {
    // (The text before a newline in the same input counts, as the composer
    // sends it: its message, then Enter.)
    const ends = /[\r\n]$/.test(data)
    const text = data.replace(/[\r\n]+$/, '').replace(/\x1b\[[\x20-\x3f]*[\x40-\x7e]|\x1b.|[\x00-\x1f\x7f]/gs, '')
    if (text) this.lastCJK = /[\u1100-\u11ff\u2e80-\u9fff\uac00-\ud7af\uf900-\ufaff\ufe30-\ufe4f\uff00-\uffef]$/u.test(text)
    if (ends) {
      this.newLineAfterCJK = this.lastCJK
      this.lastCJK = false
    } else if (text) this.newLineAfterCJK = false
  }

  // retry tries again after the session was full or after repeated WebSocket handshake failures.
  retry() {
    if (this.closed || this.ended) return
    if (!this.full && !this.wsProxyWarned) return
    this.full = false
    this.attempt = 0
    this.handshakeFails = 0
    this.setWsProxyWarned(false)
    this.open()
  }

  // resize reports this window's size. take: the user acted here, so the
  // terminal is taken over; otherwise (the window changed size) the size only
  // applies while this window is the one in charge of it.
  resize(cols: number, rows: number, take = false) {
    this.size = clampSize(cols, rows)
    if (take && !this.full) this.takeUnsent = true // a session with no room takes no actions
    if (this.isOpen()) this.sendSize(this.ws!, false)
  }

  // sendSize sends this window's size, as a takeover with take or when one
  // is waiting to be sent.
  private sendSize(ws: WebSocket, take: boolean) {
    if (this.watch) return
    take ||= this.takeUnsent
    ws.send(JSON.stringify({ t: 'resize', ...this.size, seq: ++this.sizeSeq, take }))
    if (take) {
      this.takeUnsent = false
      this.takeSeq = this.sizeSeq
    }
  }

  private setWsProxyWarned(v: boolean) {
    if (this.wsProxyWarned === v) return
    this.wsProxyWarned = v
    this.h.onWsHandshakeFailed?.(v)
  }

  private maybeWarnWsProxy() {
    if (this.wsProxyWarned || this.opens > 0 || this.closed || this.ended || this.full) return
    if (this.httpReachable && this.handshakeFails >= WS_HANDSHAKE_WARN_THRESHOLD) {
      this.setWsProxyWarned(true)
    }
  }

  private setStatus(s: Status) {
    if (this.status === s) return
    this.status = s
    if (s === 'open' || s === 'ended' || s === 'gone' || s === 'revoked' || s === 'offline') {
      this.setWsProxyWarned(false)
    }
    setLeaveGuardTerminal(this.leaveToken, !this.closed && isActiveTerminalStatus(s))
    this.h.onStatus(s)
  }

  // drop closes the current socket and forgets it, so its late events are ignored.
  private drop() {
    this.stopPing()
    const ws = this.ws
    this.ws = null
    this.gen++
    if (ws && ws.readyState !== WebSocket.CLOSED) {
      ws.onmessage = ws.onclose = ws.onerror = null
      try {
        ws.close()
      } catch {
        /* ignore */
      }
    }
  }

  // Reopen a terminal connection in place (e.g. after a clean gateway restart
  // that restored the remote mux session under the exact same session ID).
  reopen() {
    if (this.closed) return
    this.ended = false
    this.full = false
    this.offset = null
    this.epoch = null
    this.connGen = null
    this.hostReconnecting = false
    this.attempt = 0
    this.handshakeFails = 0
    this.setWsProxyWarned(false)
    this.setStatus('connecting')
    this.open()
  }

  private open() {
    if (this.closed || this.ended || this.full) return
    clearTimeout(this.timer)
    this.drop()
    const gen = this.gen
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
    const q =
      `?viewer=${this.viewer}` +
      (this.offset !== null ? `&offset=${this.offset}` : '') +
      (this.offset !== null && this.epoch ? `&epoch=${encodeURIComponent(this.epoch)}` : '')
    const path = this.watch ? `/api/shared/${this.id}/ws` : `/api/sessions/${this.id}/ws`
    const ws = new WebSocket(`${proto}//${location.host}${path}${q}`)
    ws.binaryType = 'arraybuffer'
    this.ws = ws
    let gotHello = false

    ws.onmessage = (e) => {
      if (gen !== this.gen) return
      if (typeof e.data === 'string') {
        let parsed: unknown
        try {
          parsed = JSON.parse(e.data)
        } catch {
          warnMalformedWs('non-JSON text frame')
          return
        }
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          warnMalformedWs('non-object JSON frame')
          return
        }
        const m = parsed as Record<string, any>
        if (typeof m.t !== 'string') {
          warnMalformedWs('missing string type field')
          return
        }
        if (m.t === 'hello') {
          this.opens++
          gotHello = true
          this.attempt = 0
          this.handshakeFails = 0
          this.setWsProxyWarned(false)
          this.backlog = true
          const serverEpoch = typeof m.epoch === 'string' && m.epoch ? m.epoch : null
          const epochChanged = this.epoch !== null && serverEpoch !== this.epoch
          if ((m.reset || this.offset === null || epochChanged) && !this.h.onReset(typeof m.modes === 'string' ? m.modes : '')) {
            this.drop()
            this.scheduleReconnect(1000)
            return
          }
          if (epochChanged) {
            this.discardQueueForReconnect('stale_generation')
          }
          this.epoch = serverEpoch
          this.offset = m.offset
          if (typeof m.pane_target === 'string') {
            this.paneTarget = m.pane_target
          }
          this.setStatus('open')
          const serverGen = typeof m.conn_gen === 'number' && m.conn_gen > 0 ? m.conn_gen : null
          const genChanged = this.connGen !== null && serverGen !== null && serverGen !== this.connGen
          if (m.state === 'reconnecting') {
            this.hostReconnecting = true
            if (serverGen !== null) this.connGen = serverGen
            this.discardQueueForReconnect('reconnecting')
            this.h.onHostReconnect?.({
              attempt: typeof m.attempt === 'number' && m.attempt > 0 ? m.attempt : 1,
              nextRetryAt: typeof m.next_retry_at === 'number' && m.next_retry_at > 0 ? m.next_retry_at : 0,
              reason: typeof m.reason === 'string' ? m.reason : undefined,
            })
          } else if (m.state === 'running') {
            this.hostReconnecting = false
            if (genChanged) this.discardQueueForReconnect('stale_generation')
            else if (this.queue.length > 0 && this.hasPaneMismatch()) this.discardQueueForReconnect('pane_changed')
            if (serverGen !== null) this.connGen = serverGen
            this.h.onHostReconnect?.(null)
          } else if (serverGen !== null) {
            this.connGen = serverGen
          }
          // Report this window's size without claiming control on open or
          // reconnect: if no viewer is currently in charge, the gateway
          // grants control automatically; otherwise this window follows until
          // the user produces input or explicitly takes over. A takeover the
          // old socket may have lost (takeSeq > 0) is still resent.
          const resend = this.takeSeq > 0
          this.sizeSeq = 0
          this.takeSeq = 0
          if (this.size) this.sendSize(ws, resend)
          const fgInputSeq = typeof m.fg_input_seq === 'number' && Number.isFinite(m.fg_input_seq) && m.fg_input_seq >= 0 ? m.fg_input_seq : undefined
          this.h.onHello?.(typeof m.version === 'string' ? m.version : '', typeof m.instance === 'string' ? m.instance : '', fgInputSeq)
          if (!this.watch) ws.send(JSON.stringify({ t: 'visible', v: this.looking() }))
          this.startPing(ws, gen)
        } else if (m.t === 'state') {
          const serverGen = typeof m.conn_gen === 'number' && m.conn_gen > 0 ? m.conn_gen : null
          if (m.state === 'reconnecting') {
            this.hostReconnecting = true
            if (serverGen !== null) this.connGen = serverGen
            this.discardQueueForReconnect('reconnecting')
            this.h.onHostReconnect?.({
              attempt: typeof m.attempt === 'number' && m.attempt > 0 ? m.attempt : 1,
              nextRetryAt: typeof m.next_retry_at === 'number' && m.next_retry_at > 0 ? m.next_retry_at : 0,
              reason: typeof m.reason === 'string' ? m.reason : undefined,
            })
            return
          }
          if (m.state === 'running') {
            const genChanged = this.connGen !== null && serverGen !== null && serverGen !== this.connGen
            this.hostReconnecting = false
            if (genChanged) this.discardQueueForReconnect('stale_generation')
            if (serverGen !== null) {
              this.connGen = serverGen
              if (!this.watch && ws.readyState === WebSocket.OPEN) {
                ws.send(JSON.stringify({ t: 'gen', gen: serverGen }))
              }
            }
            this.h.onHostReconnect?.(null)
            return
          }
          if (typeof m.state !== 'string' || !ENDED_STATES.has(m.state)) {
            warnMalformedWs(`unknown state: ${String(m.state)}`)
            return
          }
          this.hostReconnecting = false
          this.h.onHostReconnect?.(null)
          this.ended = true
          this.queue = []
          this.drop()
          this.setStatus('ended')
          this.h.onEnd({
            state: m.state as EndInfo['state'],
            code: typeof m.code === 'number' ? m.code : 0,
            reason: typeof m.reason === 'string' ? m.reason : '',
            reasonCode: typeof m.reason_code === 'string' ? m.reason_code : undefined,
          })
        } else if (m.t === 'input_rejected') {
          const reason: InputRejectedReason =
            typeof m.reason === 'string' && KNOWN_INPUT_REJECTED_REASONS.has(m.reason)
              ? (m.reason as InputRejectedReason)
              : 'unknown'
          if (reason === 'unknown') {
            warnMalformedWs(`unknown input_rejected reason: ${String(m.reason)}`)
          }
          const detail: InputRejectedDetail = {
            reason,
            unsent: typeof m.unsent === 'string' ? m.unsent : undefined,
            unsentBytes: typeof m.unsent_bytes === 'number' ? m.unsent_bytes : undefined,
            fgRejected: m.fg_rejected === true ? true : undefined,
          }
          this.h.onInputRejected?.(reason, detail)
        } else if (m.t === 'live') {
          if (typeof m.pane_target === 'string') {
            this.paneTarget = m.pane_target
          }
          this.backlog = false
          this.flushQueue(ws) // caught up: now it can be told whether the screen or active pane changed
          if (this.takeUnsent && this.size) this.sendSize(ws, true)
          this.h.onLive?.()
        } else if (m.t === 'error' && m.code === 'too_many_viewers') {
          // Open in too many windows already: retrying would only be refused again.
          this.full = true
          if (this.queue.length > 0) this.h.onDropped?.()
          this.queue = []
          this.takeUnsent = false
          this.takeSeq = 0
          this.drop()
          this.setStatus('full')
        } else if (m.t === 'herdr' || m.t === 'tmux' || m.t === 'meta') {
          const pt = paneTargetFromMeta(m)
          if (pt !== undefined) {
            this.paneTarget = pt
            if (this.queue.length > 0 && this.hasPaneMismatch()) {
              this.discardQueueForReconnect('pane_changed')
            }
          }
          this.h.onMeta?.(m)
        } else if (m.t === 'size') {
          if (this.takeSeq > 0 && (m.ack ?? 0) >= this.takeSeq) this.takeSeq = 0 // the takeover arrived
          if ((m.ack ?? 0) < this.sizeSeq) return // from before this window's latest request
          // Another window took over after this one's requests: a takeover
          // still waiting to be sent came before that, so it is dropped.
          if (!m.own) this.takeUnsent = false
          this.h.onSize?.(m.cols, m.rows, !!m.own)
        } else if (m.t === 'pong') {
          clearTimeout(this.pongDeadline)
          // The socket outlived a network change: send what waited meanwhile.
          if (!this.backlog) {
            this.flushQueue(ws)
            if (this.takeUnsent && this.size) this.sendSize(ws, true) // asked for while away
          }
          this.h.onLatency(Math.max(0, Date.now() - m.ts))
        } else {
          warnMalformedWs(`unknown message type: ${m.t}`)
        }
        return
      }
      if (this.offset === null) return
      const buf = e.data as ArrayBuffer
      const at = Number(new DataView(buf).getBigUint64(0))
      let data = new Uint8Array(buf, 8)
      let start = at
      // Skip any overlap with what we already took in.
      if (at < this.offset) {
        const skip = this.offset - at
        if (skip >= data.length) return
        data = data.subarray(skip)
        start = this.offset
      }
      if (!this.h.onData(data, this.backlog)) {
        // Not taken in: come back for these bytes once the terminal has caught up.
        this.offset = start
        this.drop()
        this.scheduleReconnect(1000)
        return
      }
      this.offset = start + data.length
    }

    ws.onclose = (ev) => {
      if (gen !== this.gen) return
      this.stopPing()
      this.ws = null
      if (ev.code === 4403) {
        // The owner took back the leave to watch.
        this.ended = true
        this.setStatus('revoked')
        return
      }
      if (ev.code === 4429) {
        this.full = true
        if (this.queue.length > 0) this.h.onDropped?.()
        this.queue = []
        this.takeUnsent = false
        this.takeSeq = 0
        this.setStatus('full')
      }
      if (this.closed || this.ended || this.full) return
      if (!gotHello && this.opens === 0) {
        this.handshakeFails++
        this.maybeWarnWsProxy()
      }
      // A socket refused before hello usually means the session is gone (404).
      if (!gotHello && this.attempt >= 1) void this.checkGone()
      this.scheduleReconnect()
    }
  }

  private async checkGone() {
    try {
      const r = await fetch(this.watch ? `/api/shared/${this.id}` : '/api/sessions', { credentials: 'same-origin' })
      if (r.status === 401) {
        this.ended = true
        clearTimeout(this.timer)
        await clearUserStorage(null)
        setStorageUser(null)
        allowLeave()
        location.href = '/login?next=' + encodeURIComponent(location.pathname + location.search)
        return
      }
      if (r.ok) {
        const gone = this.watch ? false : !((await r.json()) as { id: string }[]).some((s) => s.id === this.id)
        if (gone) {
          this.ended = true
          clearTimeout(this.timer)
          this.drop()
          this.setStatus('gone')
          return
        }
        this.httpReachable = true
        this.maybeWarnWsProxy()
      } else if (this.watch && r.status === 404) {
        this.ended = true
        clearTimeout(this.timer)
        this.drop()
        this.setStatus('gone')
      }
    } catch {
      /* network still down; keep trying */
    }
  }

  private scheduleReconnect(minDelay = 0) {
    if (this.closed || this.ended || this.full) return
    if (!navigator.onLine) {
      this.setStatus('offline')
      return
    }
    this.setStatus(this.offset === null ? 'connecting' : 'reconnecting')
    const base = Math.min(15_000, 400 * 2 ** this.attempt)
    const delay = Math.max(minDelay, base / 2 + Math.random() * (base / 2))
    this.attempt++
    clearTimeout(this.timer)
    this.timer = window.setTimeout(() => this.open(), delay)
  }

  private flushQueue(ws: WebSocket) {
    const now = Date.now()
    // Input typed while away is sent only if nothing was output since it was
    // typed AND the SSH transport did not go through a reconnection; otherwise
    // it could land somewhere else than intended.
    if (this.queue.length === 0) return
    if (this.hostReconnecting) {
      this.discardQueueForReconnect('reconnecting')
      return
    }
    const staleEpoch = this.epoch !== null && this.queue.some((q) => q.epoch !== null && q.epoch !== this.epoch)
    if (staleEpoch) {
      this.discardQueueForReconnect('stale_generation')
      return
    }
    const staleGen = this.connGen !== null && this.queue.some((q) => q.connGen !== null && q.connGen !== this.connGen)
    if (staleGen) {
      this.discardQueueForReconnect('stale_generation')
      return
    }
    if (this.hasPaneMismatch()) {
      this.discardQueueForReconnect('pane_changed')
      return
    }
    const unchanged = this.queue[0].offset !== null && this.queue[0].offset === this.offset
    const fresh = this.queue.filter((q) => now - q.at < QUEUE_MAX_AGE)
    if (!unchanged || fresh.length < this.queue.length) this.h.onDropped?.()
    if (unchanged) {
      for (const q of fresh) {
        if (q.paneTarget !== null) {
          ws.send(JSON.stringify({ t: 'queued_input', pane_target: q.paneTarget, data: bytesToBase64(q.data) }))
        } else {
          ws.send(q.data)
        }
        this.h.onInputSent?.(q.data)
      }
    }
    this.queue = []
  }

  private startPing(ws: WebSocket, gen: number) {
    this.stopPing()
    const ping = () => {
      if (gen !== this.gen || ws.readyState !== WebSocket.OPEN) return
      ws.send(JSON.stringify({ t: 'ping', ts: Date.now() }))
      clearTimeout(this.pongDeadline)
      this.pongDeadline = window.setTimeout(() => {
        if (gen === this.gen) ws.close()
      }, PONG_TIMEOUT)
    }
    ping()
    this.pingTimer = window.setInterval(ping, PING_EVERY)
  }

  private stopPing() {
    clearInterval(this.pingTimer)
    clearTimeout(this.pongDeadline)
  }

  // probe checks a socket that looks open but may be dead (after the tab was in
  // the background or the network flapped): no pong soon means reconnect.
  private probe(timeout: number) {
    const ws = this.ws
    if (!ws || ws.readyState !== WebSocket.OPEN) return false
    const gen = this.gen
    ws.send(JSON.stringify({ t: 'ping', ts: Date.now() }))
    clearTimeout(this.pongDeadline)
    this.pongDeadline = window.setTimeout(() => {
      if (gen === this.gen) ws.close()
    }, timeout)
    return true
  }

  private onVisible = () => {
    // Tell the gateway whether someone is looking, so it knows when to notify.
    if (this.isOpen() && !this.watch) this.ws!.send(JSON.stringify({ t: 'visible', v: this.looking() }))
    if (document.visibilityState !== 'visible' || this.closed || this.ended) return
    if (this.probe(2500)) return
    if (!this.ws || this.ws.readyState !== WebSocket.CONNECTING) {
      this.attempt = 0
      this.open()
    }
  }

  private onOnline = () => {
    if (this.closed || this.ended || this.full) return
    if (this.probe(2500)) {
      // The socket survived the outage; show it as open while the probe runs.
      if (this.offset !== null) this.setStatus('open')
      return
    }
    if (this.ws && this.ws.readyState === WebSocket.CONNECTING) return
    this.attempt = 0
    this.open()
  }

  private onOffline = () => {
    if (this.closed || this.ended || this.full) return
    this.setStatus('offline')
  }
}

// WebSocket.send takes views of an ordinary ArrayBuffer (not a
// SharedArrayBuffer); the queue keeps such views. A view of anything else is
// copied, which in practice never happens (xterm and TextEncoder give
// ordinary ones).
function ownBuffer(data: Uint8Array): Uint8Array<ArrayBuffer> {
  return data.buffer instanceof ArrayBuffer ? (data as Uint8Array<ArrayBuffer>) : new Uint8Array(data)
}
