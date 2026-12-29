import { useSyncExternalStore } from 'react'
import { api, authGen, unauthorized } from './api'
import { reloadPage } from './leaveGuard'
import { resolveScheme, type Scheme } from './terminal/themes'
import { controlChars } from './terminal/macro'
import { sanitizeLayout, type KeyLayout } from './terminal/layout'

// Per-user preferences. Cached locally for a fast first paint, synced to the
// server so a phone and a laptop share them.

export type Theme = 'system' | 'light' | 'dark'
export type RemoteClipboardMode = 'off' | 'ask' | 'allow'

export interface Prefs {
  // Stored per device in localStorage (corral.theme), never synced to the server.
  theme: Theme
  // Terminal colours are separate from the page theme: most people want a
  // dark terminal even in a light UI. A scheme id, or "ui" (see resolveScheme).
  termTheme: string
  // With termTheme "ui": the schemes for a dark and for a light page.
  termThemeDark: string
  termThemeLight: string
  fontSize: number
  keybar: boolean
  optionIsMeta: boolean
  webgl: boolean
  remoteClipboard: RemoteClipboardMode // programs on the host may write this device's clipboard (OSC 52): off, ask each time, or allow
  tapKeyboard: boolean // on touch screens, a tap on the terminal brings up the keyboard
  composerEnter: 'send' | 'newline' // what Enter does in the composer, on a computer (Shift+Enter, ⌘/Ctrl+Enter the other)
  subagentPermHold: 0 | 15 | 30 | 60 | 120 | 300 | 600 // seconds to hold Claude Code subagent PermissionRequest hooks on the web (0 = terminal directly)
  customKeys: CustomKey[] // the user's own keys on the key bar, from before layouts (see keyLayout)
  keyLayout: KeyLayout | null // the key bar's keys, once the user arranged them; null: the default (see terminal/layout.ts)
  pinnedAgents: string[] // agents pinned at the top of the agents page, by their keys (terminal/sessionName.ts agentKey), in the order pinned
  sidebarGroup: 'status' | 'project' | 'session' // how the agents list groups rows
  sidebarSort: 'recent' | 'smart' | 'name' // how rows and dynamic groups are sorted
  sidebarView: 'inbox' | 'tree' // workbench sidebar presentation mode
  defaultHome: 'agents' | 'hosts' // default landing page on /
  pinFixedOrder: boolean // keep pinned rows in manual order instead of re-sorting them by activity
  sidebarNestChildren: boolean // nest herdr child agents under their parent row
  // A sound on this device when an agent finishes ("done"), or also when it comes to need the person ("all"); its tone;
  // a program's own bell in a terminal too (see terminal/chime.ts).
  chime: 'off' | 'done' | 'all'
  chimeTone: 'bell' | 'soft' | 'ping'
  chimeBells: boolean
  // Server-evaluated push notification preferences (shared across devices).
  notifyNeeds: boolean
  notifyFailed: boolean
  notifyDone: boolean
  notifyDoneSound: boolean
  notifySubagents: 'needs' | 'all' | 'off'
  notifySubagentDelay: 0 | 30 | 60 | 120
  notifyBells: boolean
  notifyTitleOnly: boolean
  // With a terminal focused, whose keys are they: the terminal's (Corral's own shortcuts
  // that a terminal could use let go) or Corral's (workbench 11-23).
  keysFirst: 'terminal' | 'corral'
  confirmLeave: boolean // confirm before closing/refreshing with open terminals or unsent drafts
  corraldHints: boolean // show a one-time contextual helper daemon hint when a host hits a solvable SSH issue
  installHints: 'ask' | 'never' // whether to show herdr/tmux install suggestions when missing
  onboardingDismissed: boolean // permanently hide the first-run getting started checklist (reopenable from Help)
}

// A key of one's own: what it is called on the key bar, and what it sends
// (see terminal/macro.ts).
export interface CustomKey {
  label: string
  keys: string
}
export const maxCustomKeys = 24
export const maxPinned = 20 // (as the server's maxPinned)

// Screen-bound settings (fontSize, keybar) are stored separately per device class
// so desktop, tablet, and phone never overwrite each other across account sync.
export type DeviceClass = 'phone' | 'tablet' | 'desktop'
const phone = window.matchMedia('(pointer: coarse) and (max-width: 599px)').matches
const tablet = !phone && window.matchMedia('(pointer: coarse) and (min-width: 600px)').matches
export const deviceClass: DeviceClass = phone ? 'phone' : tablet ? 'tablet' : 'desktop'
export const FONT_SIZE_PREF_KEY = deviceClass === 'phone' ? 'fontSizePhone' : deviceClass === 'tablet' ? 'fontSizeTablet' : 'fontSize'
export const KEYBAR_PREF_KEY = deviceClass === 'phone' ? 'keybarPhone' : deviceClass === 'tablet' ? 'keybarTablet' : 'keybar'

function toRemoteKey(k: string): string {
  if (k === 'fontSize') return FONT_SIZE_PREF_KEY
  if (k === 'keybar') return KEYBAR_PREF_KEY
  return k
}

function serializeForStorage(s: Prefs): Record<string, unknown> {
  const { theme: _theme, fontSize, keybar, ...rest } = s
  const out: Record<string, unknown> = { ...rest }
  out[FONT_SIZE_PREF_KEY] = fontSize
  out[KEYBAR_PREF_KEY] = keybar
  return out
}

const defaults: Prefs = { theme: 'system', termTheme: 'corral-dark', termThemeDark: 'corral-dark', termThemeLight: 'corral-light', fontSize: phone ? 13 : 14, keybar: true, optionIsMeta: true, webgl: false, remoteClipboard: 'ask', tapKeyboard: false, composerEnter: 'send', subagentPermHold: 30, customKeys: [], keyLayout: null, pinnedAgents: [], sidebarGroup: 'status', sidebarSort: 'recent', sidebarView: 'tree', defaultHome: 'agents', pinFixedOrder: false, sidebarNestChildren: true, chime: 'all', chimeTone: 'bell', chimeBells: true, notifyNeeds: true, notifyFailed: true, notifyDone: true, notifyDoneSound: false, notifySubagents: 'needs', notifySubagentDelay: 30, notifyBells: true, notifyTitleOnly: false, keysFirst: 'terminal', confirmLeave: true, corraldHints: true, installHints: 'ask', onboardingDismissed: false }

// The local copy is kept per account (several people may share a device);
// until the account is known the last one used here paints the first frame.
const LAST = 'corral.prefs.last'
const cacheKey = (uid: number | null) => (uid === null ? null : 'corral.prefs.' + uid)
// Page theme is per device (not per account and never synced to the server),
// matching corral.lang in i18n.ts.
export const THEME_KEY = 'corral.theme'

function parseTheme(v: unknown): Theme | null {
  return v === 'system' || v === 'light' || v === 'dark' ? v : null
}

// One-time migration: when corral.theme does not exist yet on this device,
// seed it from this device's existing prefs cache so upgrading does not jump colours.
function readLegacyTheme(): Theme | null {
  try {
    const key = cacheKey(Number(localStorage.getItem(LAST) ?? NaN))
    const raw = key && !key.endsWith('NaN') ? localStorage.getItem(key) : null
    if (raw) {
      const parsed = JSON.parse(raw) as Record<string, unknown> | null
      const found = parseTheme(parsed?.theme)
      if (found) return found
    }
  } catch {
    /* ignore */
  }
  return null
}

function readDeviceTheme(): Theme {
  try {
    const saved = localStorage.getItem(THEME_KEY)
    if (saved !== null) return parseTheme(saved) ?? 'system'
  } catch {
    return 'system'
  }
  const legacy = readLegacyTheme()
  if (legacy) {
    writeDeviceTheme(legacy)
    return legacy
  }
  return 'system'
}

function writeDeviceTheme(theme: Theme) {
  try {
    localStorage.setItem(THEME_KEY, theme)
  } catch {
    /* ignore */
  }
}

function readCache(uid: number | null): Prefs {
  try {
    const key = cacheKey(uid ?? Number(localStorage.getItem(LAST) ?? NaN))
    const raw = key && !key.endsWith('NaN') ? localStorage.getItem(key) : null
    if (raw) {
      const parsed = JSON.parse(raw) as Record<string, unknown> | null
      const cleaned = sanitize(parsed)
      // Scrub legacy plaintext webhook URLs from existing browser localStorage caches.
      if (parsed && typeof parsed === 'object' && 'webhook' in parsed && key) {
        try {
          localStorage.setItem(key, JSON.stringify(serializeForStorage({ ...defaults, ...cleaned })))
        } catch {
          /* ignore */
        }
      }
      return { ...defaults, ...cleaned }
    }
  } catch {
    /* ignore */
  }
  return { ...defaults }
}

let owner: number | null = null
// synced is the account whose settings have come from the server on this
// page; until then the values are the local cache's or the defaults.
let synced: number | null = null
let state: Prefs = { ...readCache(null), theme: readDeviceTheme() }
const subs = new Set<() => void>()

// write is false when the cache already holds the state (another tab wrote
// it): writing back would start the other tab's storage event again.
function emit(write = true) {
  try {
    const key = cacheKey(owner)
    if (key && write) {
      localStorage.setItem(key, JSON.stringify(serializeForStorage(state)))
    }
  } catch {
    /* ignore */
  }
  applyTheme()
  subs.forEach((s) => s())
}

// Saving. Only changed fields are sent. The server takes the later arrival
// (across devices the last change to reach it wins, which is the intended
// behaviour for settings),
// except that this page's own older request never undoes its newer one: each
// page load is a writer with its own request numbers (see apiPatchSettings).
// No clock is involved. Each request names the account it is for, and the
// server refuses it if the browser is signed in as someone else by then.
// Pending changes belong to one sign-in: signing out or in drops them, and
// requests of an earlier sign-in are never sent.
const writer = Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(36).padStart(2, '0')).join('')
let seq = 0
let edits = 0 // counts changes made on this page
const editedAt = new Map<string, number>() // field -> edits count when last changed here
let pending = new Map<string, { value: unknown; prev: unknown; edit: number }>()
let generation = 0
let saveTimer: number | undefined
let queue: Promise<void> = Promise.resolve()
let retryTimer: number | undefined

export interface PrefsSaveError {
  status: number
  code: string
  message: string
  keys: string[]
}

let onPrefsSaveError: ((err: PrefsSaveError) => void) | null = null
export function setPrefsErrorHandler(fn: ((err: PrefsSaveError) => void) | null) {
  onPrefsSaveError = fn
}

function request(p: typeof pending) {
  const set: Record<string, unknown> = {}
  for (const [k, v] of p) set[toRemoteKey(k)] = v.value
  return { user: owner, writer, seq: ++seq, set }
}

// While signing out, settings are frozen: a change then would miss the final
// send and be dropped with the sign-in.
let frozen = false
export function freezePrefs(on: boolean) {
  frozen = on
  if (!on && pending.size) save()
}

function applyPatch(patch: Partial<Prefs>): boolean {
  const prevState = state
  const next = { ...state, ...patch }
  if (patch.theme !== undefined) {
    const theme = parseTheme(patch.theme) ?? 'system'
    next.theme = theme
    writeDeviceTheme(theme)
  }
  state = next
  let hasRemote = false
  for (const [k, v] of Object.entries(patch)) {
    if (k === 'theme') continue
    hasRemote = true
    edits++
    editedAt.set(k, edits)
    const existing = pending.get(k)
    const prevVal = existing ? existing.prev : (prevState as unknown as Record<string, unknown>)[k]
    pending.set(k, { value: v, prev: prevVal, edit: edits })
  }
  emit(hasRemote)
  return hasRemote
}

export function setPrefs(patch: Partial<Prefs>) {
  if (frozen) return
  if (!applyPatch(patch)) return
  clearTimeout(saveTimer)
  saveTimer = window.setTimeout(save, 600)
}

export function setPrefsNow(patch: Partial<Prefs>): Promise<void> {
  if (frozen) return Promise.resolve()
  if (!applyPatch(patch)) return queue
  save()
  return queue
}

// savePrefStrict writes a single server-validated setting immediately and
// throws ApiError on failure without overwriting local state (used for webhook).
export async function savePrefStrict<K extends keyof Prefs>(key: K, value: Prefs[K]): Promise<void> {
  if (frozen || owner === null) return
  const gen = generation
  const reqSeq = ++seq
  await api('PATCH', '/api/me/settings', { user: owner, writer, seq: reqSeq, set: { [toRemoteKey(key)]: value } })
  if (gen !== generation) return
  pending.delete(key)
  edits++
  editedAt.set(key, edits)
  state = { ...state, [key]: value }
  emit(true)
}

function save() {
  clearTimeout(saveTimer)
  saveTimer = undefined
  const gen = generation
  queue = queue.then(async () => {
    if (gen !== generation || pending.size === 0 || owner === null) return
    const sentAt = (authGen.req ?? authGen)()
    const sent = new Map(pending)
    const ctl = new AbortController()
    const timer = window.setTimeout(() => ctl.abort(), 10000)
    try {
      const res = await fetch('/api/me/settings', {
        method: 'PATCH', credentials: 'same-origin', signal: ctl.signal,
        headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(request(sent)),
      })
      if (gen !== generation) return
      if (res.ok) {
        // Accepted or superseded by this page's own newer request: either way
        // done, unless the field changed again meanwhile.
        for (const [k, v] of sent) if (pending.get(k)?.edit === v.edit) pending.delete(k)
      } else if (res.status === 400 || res.status === 401 || res.status === 403 || res.status === 409 || res.status === 422) {
        // Refused for good: invalid, disabled, signed out, or now another account.
        let code = ''
        let message = ''
        try {
          const body = (await res.json()) as { error?: { code?: string; message?: string } } | null
          code = body?.error?.code ?? ''
          message = body?.error?.message ?? ''
        } catch {
          /* ignore unreadable error body */
        }
        if (gen !== generation) return
        const rolledBack: string[] = []
        const restored = { ...state } as unknown as Record<string, unknown>
        for (const [k, v] of sent) {
          if (pending.get(k)?.edit === v.edit) {
            pending.delete(k)
            if (res.status !== 401) {
              restored[k] = v.prev
              rolledBack.push(k)
            }
          }
        }
        if (res.status === 401) {
          unauthorized(sentAt) // signed out: let the app notice
        } else {
          if (rolledBack.length > 0) {
            state = restored as unknown as Prefs
            emit(true)
            onPrefsSaveError?.({ status: res.status, code, message, keys: rolledBack })
          }
          if (res.status === 409 && owner !== null) {
            void syncPrefsFromServer(owner)
          }
        }
      } else scheduleRetry()
    } catch {
      if (gen === generation) scheduleRetry()
    } finally {
      clearTimeout(timer)
    }
  })
}

function scheduleRetry() {
  clearTimeout(retryTimer)
  retryTimer = window.setTimeout(() => pending.size && save(), 15000)
}
window.addEventListener('online', () => pending.size && save())

// Sends what is still pending right now, outside the queue, within a time
// budget: used before signing out, when an older request may be stuck. The
// request number makes it win over that older request whatever arrives first.
export async function sendPendingPrefs(budgetMs: number) {
  if (pending.size === 0 || owner === null) return
  clearTimeout(saveTimer)
  saveTimer = undefined
  const ctl = new AbortController()
  const timer = window.setTimeout(() => ctl.abort(), budgetMs)
  try {
    await fetch('/api/me/settings', {
      method: 'PATCH', credentials: 'same-origin', signal: ctl.signal,
      headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(request(pending)),
    })
  } catch {
    /* signing out anyway */
  } finally {
    clearTimeout(timer)
  }
}

// Leaving the page: pending fields go out with keepalive, which survives
// the unload; the request number keeps a late arrival from undoing anything.
function flush() {
  if (pending.size === 0 || owner === null) return
  clearTimeout(saveTimer)
  saveTimer = undefined
  void fetch('/api/me/settings', {
    method: 'PATCH', credentials: 'same-origin', keepalive: true,
    headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(request(pending)),
  }).catch(() => {})
}
window.addEventListener('pagehide', flush)
// Coming back to the page also picks up what other devices changed meanwhile.
let lastSync = 0
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'hidden') return flush()
  refreshChromeColor()
  if (pending.size) save()
  if (owner !== null && Date.now() - lastSync > 10_000) void syncPrefsFromServer(owner)
})

window.addEventListener('storage', (e) => {
  // Another tab changed this device's theme (or cleared storage): follow it at once.
  if (e.key === THEME_KEY || e.key === null) {
    const next = e.key === THEME_KEY ? (parseTheme(e.newValue) ?? 'system') : readDeviceTheme()
    if (next !== state.theme) {
      state = { ...state, theme: next }
      emit(false)
    }
    if (e.key === THEME_KEY) return
  }
  // Another tab signed in as someone else: this page's account is gone.
  if (e.key === LAST && owner !== null && e.newValue !== String(owner)) reloadPage()
  // Another tab of this browser changed a setting: follow it at once, except
  // for fields changed here that are still being saved.
  if (owner !== null && e.key === cacheKey(owner) && e.newValue) {
    try {
      const other = sanitize(JSON.parse(e.newValue)) as Record<string, unknown>
      for (const k of pending.keys()) delete other[k]
      state = { ...state, ...other }
      emit(false)
    } catch {
      /* ignore */
    }
  }
})

// Forget the signed-in account's pending work and in-memory preferences (sign-out).
// Device theme is preserved.
export function resetPrefsSession() {
  synced = null
  generation++
  pending = new Map()
  editedAt.clear()
  queue = Promise.resolve() // requests of the old sign-in no longer hold up new ones
  clearTimeout(saveTimer)
  clearTimeout(retryTimer)
  saveTimer = undefined
  owner = null
  state = { ...defaults, theme: state.theme }
  emit(false)
}

// Values from the server or the local cache are checked, not trusted.
// theme is intentionally omitted: it lives per device in corral.theme.
function sanitize(raw: unknown, opts?: { fromServer?: boolean }): Partial<Prefs> {
  const o = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const out: Partial<Prefs> = {}
  for (const k of ['termTheme', 'termThemeDark', 'termThemeLight'] as const) if (typeof o[k] === 'string' && /^[a-z0-9][a-z0-9-]{0,63}$/.test(o[k] as string)) out[k] = o[k] as string
  const rawFont = o[FONT_SIZE_PREF_KEY]
  if (Number.isInteger(rawFont) && (rawFont as number) >= 9 && (rawFont as number) <= 28) out.fontSize = rawFont as number
  const rawKeybar = o[KEYBAR_PREF_KEY]
  if (typeof rawKeybar === 'boolean') out.keybar = rawKeybar
  if (o.remoteClipboard === 'off' || o.remoteClipboard === 'ask' || o.remoteClipboard === 'allow') {
    out.remoteClipboard = o.remoteClipboard
  } else if (typeof o.remoteClipboard === 'boolean') {
    // Legacy boolean migration:
    // - false was always an explicit opt-out (old default was true) -> 'off'.
    // - true from the server means the user explicitly patched it (server only persists changed fields) -> 'allow'.
    // - true from local cache is ambiguous (cache serialized all defaults) -> safe default 'ask'.
    out.remoteClipboard = o.remoteClipboard ? (opts?.fromServer ? 'allow' : 'ask') : 'off'
  }
  if (o.composerEnter === 'send' || o.composerEnter === 'newline') out.composerEnter = o.composerEnter
  if (o.subagentPermHold === 0 || o.subagentPermHold === 15 || o.subagentPermHold === 30 || o.subagentPermHold === 60 || o.subagentPermHold === 120 || o.subagentPermHold === 300 || o.subagentPermHold === 600) out.subagentPermHold = o.subagentPermHold
  if (o.keysFirst === 'terminal' || o.keysFirst === 'corral') out.keysFirst = o.keysFirst
  if (o.installHints === 'ask' || o.installHints === 'never') out.installHints = o.installHints
  if (o.chime === 'off' || o.chime === 'done' || o.chime === 'all') out.chime = o.chime
  if (o.chimeTone === 'bell' || o.chimeTone === 'soft' || o.chimeTone === 'ping') out.chimeTone = o.chimeTone
  if (o.notifySubagents === 'needs' || o.notifySubagents === 'all' || o.notifySubagents === 'off') out.notifySubagents = o.notifySubagents
  if (o.notifySubagentDelay === 0 || o.notifySubagentDelay === 30 || o.notifySubagentDelay === 60 || o.notifySubagentDelay === 120) out.notifySubagentDelay = o.notifySubagentDelay
  if (o.sidebarGroup === 'status' || o.sidebarGroup === 'project' || o.sidebarGroup === 'session') out.sidebarGroup = o.sidebarGroup
  if (o.sidebarSort === 'recent' || o.sidebarSort === 'smart' || o.sidebarSort === 'name') out.sidebarSort = o.sidebarSort
  if (o.sidebarView === 'inbox' || o.sidebarView === 'tree') out.sidebarView = o.sidebarView
  if (o.defaultHome === 'agents' || o.defaultHome === 'hosts') out.defaultHome = o.defaultHome
  for (const k of ['optionIsMeta', 'webgl', 'tapKeyboard', 'chimeBells', 'notifyNeeds', 'notifyFailed', 'notifyDone', 'notifyDoneSound', 'notifyBells', 'notifyTitleOnly', 'pinFixedOrder', 'sidebarNestChildren', 'confirmLeave', 'corraldHints', 'onboardingDismissed'] as const) if (typeof o[k] === 'boolean') out[k] = o[k] as boolean
  if (Array.isArray(o.customKeys) && o.customKeys.length <= maxCustomKeys) {
    const text = (v: unknown, max: number) => typeof v === 'string' && v.trim() !== '' && [...v].length <= max && !controlChars.test(v)
    const keys = o.customKeys.filter((k): k is CustomKey => !!k && typeof k === 'object' && text(k.label, 12) && text(k.keys, 200))
    if (keys.length === o.customKeys.length) out.customKeys = keys.map((k) => ({ label: k.label, keys: k.keys }))
  }
  const layout = sanitizeLayout(o.keyLayout)
  if (layout) out.keyLayout = layout
  // (As the server checks them: at most maxPinned, none twice.)
  if (Array.isArray(o.pinnedAgents) && o.pinnedAgents.length <= maxPinned && o.pinnedAgents.every((k) => typeof k === 'string' && k.length >= 1 && new TextEncoder().encode(k).length <= 200 && !controlChars.test(k)) && new Set(o.pinnedAgents).size === o.pinnedAgents.length) out.pinnedAgents = [...(o.pinnedAgents as string[])]
  return out
}

// syncUserLang sends the signed-in user's UI language to the server so
// server-side notifications (e.g. webhooks and delivery log titles) match the
// user's own language rather than the site-wide default.
export async function syncUserLang(lang: 'zh-CN' | 'en'): Promise<void> {
  if (frozen || owner === null) return
  const reqSeq = ++seq
  try {
    await api('PATCH', '/api/me/settings', { user: owner, writer, seq: reqSeq, set: { lang } }, { timeoutMs: 3000 })
  } catch {
    /* non-fatal: UI language stays saved locally */
  }
}

export async function syncPrefsFromServer(userId: number, currentLang?: 'zh-CN' | 'en') {
  if (owner !== userId) {
    resetPrefsSession()
    owner = userId
    state = { ...readCache(userId), theme: state.theme }
    try {
      localStorage.setItem(LAST, String(userId))
    } catch {
      /* ignore */
    }
    emit()
  }
  const gen = generation
  const startedAt = edits
  lastSync = Date.now()
  try {
    const rawRemote = await api<Record<string, unknown>>('GET', '/api/me/settings')
    const remote = sanitize(rawRemote, { fromServer: true })
    if (gen !== generation || owner !== userId) return // signed out or switched meanwhile
    // Fields changed on this page after the request went out keep their
    // local value, saved or not: the response may predate them.
    for (const [k, at] of editedAt) if (at > startedAt) delete (remote as Record<string, unknown>)[k]
    for (const k of pending.keys()) delete (remote as Record<string, unknown>)[k] // not saved yet

    state = { ...defaults, ...state, ...remote }
    synced = userId
    emit()
    if (currentLang && rawRemote?.lang !== currentLang) {
      void syncUserLang(currentLang)
    }
  } catch {
    /* keep local */
  }
}

// prefsConfirmed is true once the account's own settings are known (a
// setting that permits something is not taken from the defaults).
export function prefsConfirmed(): boolean {
  return synced !== null && synced === owner
}

export function getPrefs(): Prefs {
  return state
}

export function usePrefs(): Prefs {
  return useSyncExternalStore(
    (cb) => {
      subs.add(cb)
      return () => subs.delete(cb)
    },
    () => state,
  )
}

export function usePrefsConfirmed(): boolean {
  return useSyncExternalStore(
    (cb) => {
      subs.add(cb)
      return () => subs.delete(cb)
    },
    prefsConfirmed,
  )
}

const media = window.matchMedia('(prefers-color-scheme: dark)')
media.addEventListener('change', () => {
  // A new snapshot, so components reading isDark()/isTermDark() re-render.
  state = { ...state }
  applyTheme()
  subs.forEach((s) => s())
})

export function isDark(): boolean {
  return state.theme === 'dark' || (state.theme === 'system' && media.matches)
}

export function termScheme(): Scheme {
  const dark = isDark()
  if (state.termTheme === 'ui') return resolveScheme(dark ? state.termThemeDark : state.termThemeLight, dark)
  return resolveScheme(state.termTheme, dark)
}

export function isTermDark(): boolean {
  return termScheme().dark
}

// The browser chrome colour (status bar, tab strip) follows the page, or the
// terminal while one is open. Kept in sync with --chrome-bg for the fixed
// status-bar band (app.css .status-bar-band) as well as meta[name="theme-color"].
let chromeOverride: string | null = null
let chromeRefreshRaf = 0
let chromeRefreshSeq = 0

export function getChromeColor(): string {
  return chromeOverride ?? (isDark() ? '#0f1115' : '#ffffff')
}

function writeThemeColor(c: string) {
  document.querySelectorAll('meta[name="theme-color"]').forEach((m) => m.setAttribute('content', c))
}

function nudgeHexColor(c: string): string {
  const m6 = /^#([0-9a-f]{6})$/i.exec(c.trim())
  if (m6) {
    const hex = m6[1]
    const b = parseInt(hex.slice(4, 6), 16) ^ 1
    return '#' + hex.slice(0, 4) + b.toString(16).padStart(2, '0')
  }
  const m3 = /^#([0-9a-f]{3})$/i.exec(c.trim())
  if (m3) {
    const [r, g, b] = m3[1]
    const nb = parseInt(b + b, 16) ^ 1
    return '#' + r + r + g + g + nb.toString(16).padStart(2, '0')
  }
  return c === '#fffffe' ? '#ffffff' : '#fffffe'
}

function cancelChromeRefresh() {
  chromeRefreshSeq++
  if (chromeRefreshRaf) {
    if (typeof cancelAnimationFrame === 'function') cancelAnimationFrame(chromeRefreshRaf)
    chromeRefreshRaf = 0
  }
}

export function setChromeColor(c: string | null) {
  chromeOverride = c
  paintChrome()
}

// Re-assert theme-color with a 1-LSB temporary nudge and restore on the next
// animation frame so iOS Safari / standalone PWAs re-sample the status bar
// after an overlay scrim closes or the app returns to the foreground.
export function refreshChromeColor() {
  cancelChromeRefresh()
  const c = getChromeColor()
  document.documentElement.style?.setProperty('--chrome-bg', c)
  writeThemeColor(nudgeHexColor(c))
  const token = chromeRefreshSeq
  if (typeof requestAnimationFrame === 'function') {
    chromeRefreshRaf = requestAnimationFrame(() => {
      chromeRefreshRaf = 0
      if (token !== chromeRefreshSeq) return
      const cur = getChromeColor()
      document.documentElement.style?.setProperty('--chrome-bg', cur)
      writeThemeColor(cur)
    })
  } else {
    writeThemeColor(c)
  }
}

function paintChrome() {
  cancelChromeRefresh()
  const c = getChromeColor()
  document.documentElement.style?.setProperty('--chrome-bg', c)
  writeThemeColor(c)
}

// (Which theme was last put on: the transitions held off only as it changes.)
let themeOn = ''
export function applyTheme() {
  const root = document.documentElement
  const now = state.theme + (media.matches ? ':dark' : ':light')
  if (themeOn && now !== themeOn) {
    // Recoloured in one frame: the controls' colour transitions held off
    // until it is drawn (two frames: the terminal's colours come with the
    // render after), else they trail the page by 0.12s — motion-1105.
    root.classList.add('theme-switching')
    requestAnimationFrame(() => requestAnimationFrame(() => root.classList.remove('theme-switching')))
  }
  themeOn = now
  if (state.theme === 'system') root.removeAttribute('data-theme')
  else root.setAttribute('data-theme', state.theme)
  paintChrome()
}

applyTheme()
