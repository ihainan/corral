import { registerDraftCheck } from '../leaveGuard'
import { AUTH_EVENT, local as localStore, session as tabStore, storageUser, userStorageKey } from '../storage'
import { expandLabelsNormalized } from './sendText'

// The composer's memory: unsent drafts by conversation/session are persisted in
// user-scoped localStorage so they survive closing the tab or opening a new tab
// from a notification; per-session sent command history and pending sends stay
// in this tab's sessionStorage so sensitive command history is never written to
// localStorage. A change of account or sign-out clears all of it.
const drafts = new Map<string, string>()
const touchedDrafts = new Set<string>()
const draftKeyListeners = new Map<string, Set<() => void>>()

function notifyDraftKey(session: string) {
  const listeners = draftKeyListeners.get(session)
  if (!listeners) return
  for (const fn of [...listeners]) fn()
}

function notifyAllDraftKeys() {
  for (const listeners of [...draftKeyListeners.values()]) {
    for (const fn of [...listeners]) fn()
  }
}

export function subscribeDraftKey(session: string, fn: () => void): () => void {
  let set = draftKeyListeners.get(session)
  if (!set) {
    set = new Set()
    draftKeyListeners.set(session, set)
  }
  set.add(fn)
  return () => {
    const cur = draftKeyListeners.get(session)
    if (!cur) return
    cur.delete(fn)
    if (cur.size === 0) draftKeyListeners.delete(session)
  }
}

export const getDraft = (session: string) => drafts.get(session) ?? ''
export function keepDraft(session: string, text: string) {
  const prev = drafts.get(session) ?? ''
  const had = drafts.has(session)
  touchedDrafts.add(session)
  if (text) drafts.set(session, text)
  else drafts.delete(session)
  saveSoon()
  if (prev !== text) notifyDraftKey(session)
  if (had !== !!text) draftsChanged()
}

// Which agents have words typed and not sent (the agents page's list marks
// them, doc UI item 20): told when one comes or goes, not at each key.
export const DRAFTS_EVENT = 'corral:drafts'
const draftsChanged = () => typeof window !== 'undefined' && window.dispatchEvent(new Event(DRAFTS_EVENT))
// (An agent's composer's: "agents <row key>", a tmux pane's after it.)
export const hasAgentDraft = (rowKey: string) => {
  const k = 'agents ' + rowKey
  for (const [d, v] of drafts) if ((d === k || d.startsWith(k + ' ')) && v.trim()) return true
  return false
}

// Sent messages, oldest first, per session (keyed per terminal session/pane).
// Kept in this browser tab's own storage alongside drafts so a reload keeps
// them, and cleared when the tab closes or the account changes.
const HISTORY_MAX = 50
const EMPTY_HISTORY: readonly string[] = []
const historyBySession = new Map<string, string[]>()
export const sentHistory = (session: string): readonly string[] => historyBySession.get(session) ?? EMPTY_HISTORY
export function remember(session: string, text: string) {
  if (!session || !text.trim()) return
  const prev = historyBySession.get(session) ?? EMPTY_HISTORY
  historyBySession.set(session, [...prev.filter((h) => h !== text), text].slice(-HISTORY_MAX))
  saveSoon()
}

// Messages sent from the agents page whose fate is not known yet (not seen
// in the agent's log), by agent: kept with the drafts, so a reload does not
// forget one that may never have gone. What each holds is the page's to say.
let sent: Record<string, unknown[]> = {}
export const keptSent = (): Readonly<Record<string, unknown[]>> => sent
export function keepSent(all: Record<string, unknown[]>) {
  sent = Object.fromEntries(Object.entries(all).filter(([, v]) => v.length))
  saveSoon()
}

// Answers being typed to agents (the reply dialog), by session and pane.
const replies = new Map<string, string>()
export const getReplyDraft = (key: string) => replies.get(key) ?? ''
export function keepReplyDraft(key: string, text: string) {
  if (text) replies.set(key, text)
  else replies.delete(key)
}

// Long pastes into the composer: shown there as a label ("[粘贴 3 · 120 行]",
// before 11-13 "[Pasted text #1, 120 lines]"), sent as the text itself. Kept with the drafts (sent ones too,
// so an entry brought back from the history still expands); past a few the
// oldest that no draft (one put aside while going through the history is
// kept as the draft) or history entry holds goes.
const PASTES_MAX = 50
const pastes = new Map<string, string>()
let pasteN = 0
// What each composer shows now (an entry brought back from the history is
// shown while the draft kept is the one put aside).
const shown = new Map<string, string>()
export function showDraft(session: string, text: string) {
  if (text) shown.set(session, text)
  else shown.delete(session)
}
const inUse = (l: string) => {
  for (const list of historyBySession.values()) if (list.some((h) => h.includes(l))) return true
  for (const d of drafts.values()) if (d.includes(l)) return true
  for (const d of shown.values()) if (d.includes(l)) return true
  for (const ps of Object.values(sent)) {
    for (const p of ps) {
      if (!p || typeof p !== 'object') continue
      const rec = p as { shown?: unknown; text?: unknown }
      if (typeof rec.shown === 'string' && rec.shown.includes(l)) return true
      if (typeof rec.text === 'string' && rec.text.includes(l)) return true
    }
  }
  return false
}

// Files put up to the host from a composer: shown in the draft as a label
// ("[图片 3]", "[文件 4]"; before 11-13 "[图片 #3：shot.png]") with a chip over the box, sent as what the agent
// reads — the path, quoted as the upload put it (send). Kept with the
// drafts, apart from the pastes and never given up for them (each is
// small); past a few the oldest no draft or history entry holds goes.
// host: the host it was put on (a label taken to another host's composer
// is not sent there).
function makeTabTag(): string {
  const buf = new Uint8Array(4)
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(buf)
    const v = ((buf[0] << 24) | (buf[1] << 16) | (buf[2] << 8) | buf[3]) >>> 0
    return v.toString(36).padStart(6, '0').slice(-6)
  }
  return Math.random().toString(36).slice(2, 8).padEnd(6, '0')
}
const tabTag = makeTabTag()

export type Attached = { label: string; send: string; path: string; name: string; image: boolean; host: number; size?: number } // (size: as it went up, where known)
const ATTACHED_MAX = 200
const RECENT_FILES_MAX = 40
const attached = new Map<string, Attached>()
let attachN = 0
let attachedDirty = false

const POSSIBLE_STORED_LABEL_RE =
  /\[(?:图片|文件|Attached (?:image|file)) #[0-9a-zA-Z_-]+[：:] ?[^\]\n]{1,60}\]|\[(?:图片|Picture|文件|File) \d+(?:-[0-9a-z]+)?\]|\[(?:粘贴|Pasted) [^\]]+\]/g

function mergeAttachmentsFromSaved(src: SavedDraftsPayload) {
  for (const p of src.pastes ?? []) {
    if (Array.isArray(p) && typeof p[0] === 'string' && typeof p[1] === 'string' && !pastes.has(p[0])) {
      pastes.set(p[0], p[1])
    }
  }
  if (Number.isInteger(src.n)) pasteN = Math.max(pasteN, src.n as number)
  for (const a of [...(src.recentFiles ?? []), ...(src.files ?? [])]) {
    if (
      a &&
      typeof a.label === 'string' &&
      typeof a.send === 'string' &&
      typeof a.path === 'string' &&
      typeof a.name === 'string' &&
      typeof a.host === 'number' &&
      !attached.has(a.label)
    ) {
      attached.set(a.label, {
        label: a.label,
        send: a.send,
        path: a.path,
        name: a.name,
        image: !!a.image,
        host: a.host,
        ...(typeof a.size === 'number' ? { size: a.size } : {}),
      })
    }
  }
  if (Number.isInteger(src.fn)) attachN = Math.max(attachN, src.fn as number)
}

function hydrateMissingLabelsFromStorage(text: string): void {
  if (owner === null || authDisarmed || !text.includes('[')) return
  let missing = false
  for (const m of text.matchAll(POSSIBLE_STORED_LABEL_RE)) {
    const label = m[0]
    if (!attached.has(label) && !pastes.has(label)) {
      missing = true
      break
    }
  }
  if (!missing) return
  const savedLocal = readSaved(localStore.get(DRAFT_STORE))
  if (savedLocal && savedLocal.uid === owner) {
    mergeAttachmentsFromSaved(savedLocal)
  }
  const savedTab = readSaved(tabStore.get(STORE))
  if (savedTab && savedTab.uid === owner) {
    mergeAttachmentsFromSaved(savedTab)
  }
}

export function keepAttached(a: Omit<Attached, 'label'>, label: (n: string | number) => string): Attached {
  return keepAttachedBatch([{ item: a, label }])[0]
}
// Register multiple attachments together before evicting unused entries so
// restoring several images at once (e.g. Claude Code Rewind) never lets a later
// item evict an earlier item in the same batch before the draft is written.
export function keepAttachedBatch(
  items: readonly { item: Omit<Attached, 'label'>; label: (n: string | number) => string }[],
): Attached[] {
  const added: Attached[] = []
  const keep = new Set<string>()
  for (const { item, label } of items) {
    let l = label(`${++attachN}-${tabTag}`)
    while (attached.has(l)) l = label(`${++attachN}-${tabTag}`)
    const one = { ...item, label: l }
    attached.set(one.label, one)
    added.push(one)
    keep.add(one.label)
  }
  for (const old of attached.keys()) {
    if (attached.size <= ATTACHED_MAX) break
    if (!keep.has(old) && !inUse(old)) attached.delete(old)
  }
  if (added.length > 0) {
    attachedDirty = true
    if (owner !== null && !authDisarmed) {
      clearTimeout(saveTimer)
      save()
    } else {
      saveSoon()
    }
  }
  return added
}
// The files a text holds, in the order it holds them (each once).
export function attachedIn(s: string): Attached[] {
  hydrateMissingLabelsFromStorage(s)
  const at: [number, Attached][] = []
  for (const a of attached.values()) {
    const i = s.indexOf(a.label)
    if (i >= 0) at.push([i, a])
  }
  return at.sort((x, y) => x[0] - y[0]).map(([, a]) => a)
}

// What of a text cannot be sent as it is: a file put on another host than
// this one, or a label of a file whose path is not known (any more: the
// tab's storage lost it). label: a whole label's pattern. Its words, to be
// said; null where all is well — or where the text is too long to send at
// all (max, as expandPastes is given it: that says so). A long paste's text
// is looked at as it will be sent.
export function unsendable(s: string, host: number, label: RegExp, max: number, normalized = false): { other?: Attached; lost?: string } | null {
  hydrateMissingLabelsFromStorage(s)
  const text = normalized ? expandLabelsNormalized(s, pastes, 2 * max + (64 << 10)) : pastesExpanded(s, max)
  if (text === null) return null
  if (text !== s) hydrateMissingLabelsFromStorage(text)
  const other = attachedIn(text).find((a) => a.host !== host)
  if (other) return { other }
  for (const m of text.matchAll(label)) if (!attached.has(m[0])) return { lost: m[0] }
  return null
}
// The long pastes a text holds, in the order it holds them (each once): a
// card each over the box, to read it whole or take it out.
export function pastesIn(s: string): { label: string; text: string }[] {
  hydrateMissingLabelsFromStorage(s)
  const at: [number, { label: string; text: string }][] = []
  for (const [label, text] of pastes) {
    const i = s.indexOf(label)
    if (i >= 0) at.push([i, { label, text }])
  }
  return at.sort((x, y) => x[0] - y[0]).map(([, p]) => p)
}
export function keepPaste(text: string, label: (n: string | number) => string): string {
  let l = label(`${++pasteN}-${tabTag}`)
  while (pastes.has(l)) l = label(`${++pasteN}-${tabTag}`)
  pastes.set(l, text)
  for (const old of pastes.keys()) {
    if (pastes.size <= PASTES_MAX) break
    if (old !== l && !inUse(old)) pastes.delete(old)
  }
  saveSoon()
  return l
}
// The text with its labels expanded, or null past max characters (counted as
// it goes, so a label repeated many times is not expanded first).
// (Files put up go in as what the agent reads, their paths — also ones a
// paste holds: the pastes first, then the files, each once.)
export function expandPastes(s: string, max: number): string | null {
  hydrateMissingLabelsFromStorage(s)
  const t = pastesExpanded(s, max)
  if (t === null) return null
  if (t !== s) hydrateMissingLabelsFromStorage(t)
  return expandLabels(t, new Map([...attached].map(([l, a]) => [l, a.send])), max)
}
// Normalized UTF-8 byte-capped variant for the chat page: normalizes chunks
// with normalizeSendText before checking maxBytes, so inputs that shrink into
// the 100 KiB limit after normalization (e.g. CRLF, U+2028, or stripped
// control chars in raw drafts or previously saved pastes) are never rejected.
export function expandPastesNormalized(s: string, maxBytes: number): string | null {
  hydrateMissingLabelsFromStorage(s)
  const t = expandLabelsNormalized(s, pastes, 2 * maxBytes + (64 << 10))
  if (t === null) return null
  if (t !== s) hydrateMissingLabelsFromStorage(t)
  return expandLabelsNormalized(t, new Map([...attached].map(([l, a]) => [l, a.send])), maxBytes)
}
const LINE_BREAK_CHAR = /[\n\r\v\f\u0085\u2028\u2029]/
function isolateClaudePictures(s: string): string {
  hydrateMissingLabelsFromStorage(s)
  let t = s
  for (const a of attached.values()) {
    if (!a.image || !t.includes(a.label)) continue
    const label = new RegExp('[ \\t]*' + a.label.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '[ \\t]*', 'g')
    t = t.replace(label, (m, at: number, all: string) => {
      const end = at + m.length
      return (at === 0 || LINE_BREAK_CHAR.test(all[at - 1]) ? '' : '\n') + a.label + (end === all.length || LINE_BREAK_CHAR.test(all[end]) ? '' : '\n')
    })
  }
  return t
}
// As expandPastes, for Claude Code: it takes a path for a picture only alone on
// its line (among words it stays words, and no picture goes: 2.1.318), so each
// picture's label is given a line of its own first.
export function expandForClaude(s: string, max: number): string | null {
  return expandPastes(isolateClaudePictures(s), max)
}
export function expandForClaudeNormalized(s: string, maxBytes: number): string | null {
  return expandPastesNormalized(isolateClaudePictures(s), maxBytes)
}
// (Before the files are, a label may be longer than its path: the text in between bounded apart.)
const pastesExpanded = (s: string, max: number) => expandLabels(s, pastes, 2 * max + (64 << 10))
function expandLabels(s: string, labels: Map<string, string>, max: number): string | null {
  let out = ''
  let rest = s
  const of = (l: string) => labels.get(l)!
  for (;;) {
    let at = -1
    let label = ''
    for (const l of labels.keys()) {
      const i = rest.indexOf(l)
      if (i >= 0 && (at < 0 || i < at)) [at, label] = [i, l]
    }
    if (at < 0) break
    out += rest.slice(0, at) + of(label)
    rest = rest.slice(at + label.length)
    if (out.length > max) return null
  }
  out += rest
  return out.length > max ? null : out
}

// Whose they are: a change of account (also learning who is signed in, at
// start) ends the memory of the one before, and brings back what was kept
// for this account (unsent drafts from user-scoped localStorage; sent history
// and pending sends from this tab's sessionStorage).
const STORE = 'corral.drafts'
const DRAFT_STORE = 'corral.composerDrafts'
const STORE_MAX = 2_000_000 // characters; past it the pastes are not kept
let owner: number | null = null
let saveTimer: ReturnType<typeof setTimeout> | undefined
let authDisarmed = false
let savedAuthEvent: string | null = null
let sawStorageUser = false

function readRawAuthEvent(): string | null {
  try {
    return typeof window !== 'undefined' ? window.localStorage.getItem(AUTH_EVENT) : null
  } catch {
    return null
  }
}

function parseAuthEventUid(raw: string | null): number | null {
  if (!raw) return null
  const colon = raw.indexOf(':')
  if (colon < 0) return null
  const n = Number(raw.slice(colon + 1))
  return Number.isInteger(n) && n > 0 ? n : null
}

function disarmForAuthChange() {
  clearTimeout(saveTimer)
  saveTimer = undefined
  authDisarmed = true
  owner = null
  sawStorageUser = false
  drafts.clear()
  touchedDrafts.clear()
  replies.clear()
  pastes.clear()
  attached.clear()
  attachedDirty = false
  shown.clear()
  historyBySession.clear()
  sent = {}
  notifyAllDraftKeys()
  draftsChanged()
}

type SavedDraftsPayload = {
  uid?: number
  drafts?: Record<string, string>
  pastes?: [string, string][]
  n?: number
  files?: Attached[]
  recentFiles?: Attached[]
  fn?: number
  sent?: Record<string, unknown>
  history?: Record<string, unknown>
}

function readSaved(raw: string | null): SavedDraftsPayload | null {
  try {
    return JSON.parse(raw ?? 'null')
  } catch {
    return null
  }
}

export function draftsFor(uid: number | null) {
  if (uid === owner && !authDisarmed) return
  const prevOwner = owner
  clearTimeout(saveTimer)
  saveTimer = undefined
  drafts.clear()
  touchedDrafts.clear()
  replies.clear()
  pastes.clear()
  attached.clear()
  attachedDirty = false
  shown.clear()
  historyBySession.clear()
  sent = {}
  owner = uid
  authDisarmed = false
  savedAuthEvent = uid === null ? null : readRawAuthEvent()
  sawStorageUser = uid !== null && storageUser() === uid
  const savedLocal = readSaved(localStore.get(DRAFT_STORE))
  const savedTab = readSaved(tabStore.get(STORE))
  if (uid === null) {
    localStore.remove(DRAFT_STORE)
    if (prevOwner !== null) {
      try {
        if (typeof window !== 'undefined') window.localStorage.removeItem(userStorageKey(DRAFT_STORE, prevOwner))
      } catch {
        /* unavailable */
      }
    }
    tabStore.remove(STORE)
    notifyAllDraftKeys()
    draftsChanged()
    return
  }
  const localValid = !!savedLocal && savedLocal.uid === uid
  const tabValid = !!savedTab && savedTab.uid === uid
  if (!localValid && savedLocal) localStore.remove(DRAFT_STORE)
  if (!tabValid && savedTab) tabStore.remove(STORE)
  if (!localValid && !tabValid) {
    notifyAllDraftKeys()
    draftsChanged()
    return
  }
  if (localValid && savedLocal) {
    for (const [k, v] of Object.entries(savedLocal.drafts ?? {})) if (typeof v === 'string' && v) drafts.set(k, v)
    mergeAttachmentsFromSaved(savedLocal)
  }
  if (tabValid && savedTab) {
    // Migrate any legacy tab-only drafts not already present in localStorage.
    for (const [k, v] of Object.entries(savedTab.drafts ?? {})) {
      if (typeof v === 'string' && v && !drafts.has(k)) {
        drafts.set(k, v)
        touchedDrafts.add(k)
      }
    }
    mergeAttachmentsFromSaved(savedTab)
    for (const [k, v] of Object.entries(savedTab.sent ?? {})) if (Array.isArray(v) && v.length) sent[k] = v
    for (const [k, v] of Object.entries(savedTab.history ?? {})) {
      if (!k || !Array.isArray(v)) continue
      const items = v.filter((s): s is string => typeof s === 'string' && !!s.trim()).slice(-HISTORY_MAX)
      if (items.length) historyBySession.set(k, items)
    }
  }
  notifyAllDraftKeys()
  draftsChanged()
}

function textUsesLabel(texts: Iterable<string>, label: string): boolean {
  for (const v of texts) if (v.includes(label)) return true
  return false
}

function save() {
  saveTimer = undefined
  if (owner === null || authDisarmed) return
  const curUid = storageUser()
  if ((curUid !== null && curUid !== owner) || (sawStorageUser && curUid !== owner)) {
    disarmForAuthChange()
    return
  }
  const rawAuth = readRawAuthEvent()
  if (rawAuth !== savedAuthEvent) {
    if (owner !== null && curUid === owner && parseAuthEventUid(rawAuth) === owner) {
      savedAuthEvent = rawAuth
      sawStorageUser = true
      const saved = readSaved(localStore.get(DRAFT_STORE))
      if (saved && saved.uid === owner) mergeAttachmentsFromSaved(saved)
    } else {
      disarmForAuthChange()
      return
    }
  }

  // 1. Persist unsent drafts and a bounded recent-attachments ring in user-scoped
  //    localStorage, applying ONLY keys modified or cleared by this tab on top of
  //    the latest stored drafts so concurrent edits/clears/sends in other tabs are
  //    never overwritten and recently uploaded image/file tokens never vanish across
  //    sends, putBacks, reloads, or sibling windows.
  if (touchedDrafts.size > 0 || attachedDirty) {
    const existingLocal = readSaved(localStore.get(DRAFT_STORE))
    const mergedDrafts: Record<string, string> = {}
    const mergedPastes = new Map<string, string>()
    const mergedFiles = new Map<string, Attached>()
    let nextPasteN = pasteN
    let nextAttachN = attachN
    if (existingLocal && existingLocal.uid === owner) {
      for (const [k, v] of Object.entries(existingLocal.drafts ?? {})) {
        if (typeof v === 'string' && v) mergedDrafts[k] = v
      }
      for (const p of existingLocal.pastes ?? []) {
        if (Array.isArray(p) && typeof p[0] === 'string' && typeof p[1] === 'string') mergedPastes.set(p[0], p[1])
      }
      for (const a of [...(existingLocal.recentFiles ?? []), ...(existingLocal.files ?? [])]) {
        if (a && typeof a.label === 'string' && typeof a.send === 'string' && typeof a.path === 'string' && typeof a.name === 'string' && typeof a.host === 'number') {
          mergedFiles.delete(a.label)
          mergedFiles.set(a.label, a)
        }
      }
      if (Number.isInteger(existingLocal.n)) nextPasteN = Math.max(nextPasteN, existingLocal.n as number)
      if (Number.isInteger(existingLocal.fn)) nextAttachN = Math.max(nextAttachN, existingLocal.fn as number)
    }
    for (const k of touchedDrafts) {
      const v = drafts.get(k)
      if (v) mergedDrafts[k] = v
      else delete mergedDrafts[k]
    }
    touchedDrafts.clear()
    attachedDirty = false
    for (const [l, v] of pastes) mergedPastes.set(l, v)
    for (const [l, a] of attached) {
      mergedFiles.delete(l)
      mergedFiles.set(l, a)
    }
    const draftValues = Object.values(mergedDrafts)
    const heldPastes = draftValues.length > 0 ? [...mergedPastes].filter(([l]) => textUsesLabel(draftValues, l)) : []
    const fileSearchTexts = [...draftValues, ...heldPastes.map(([, v]) => v)]
    const allMergedFiles = [...mergedFiles.values()]
    const heldFiles = fileSearchTexts.length > 0 ? allMergedFiles.filter((a) => textUsesLabel(fileSearchTexts, a.label)) : []
    const heldFileSet = new Set(heldFiles.map((a) => a.label))
    const recentFiles = allMergedFiles.filter((a) => !heldFileSet.has(a.label)).slice(-RECENT_FILES_MAX)
    if (draftValues.length === 0 && heldFiles.length === 0 && recentFiles.length === 0) {
      localStore.remove(DRAFT_STORE)
    } else {
      const keepLocal = {
        uid: owner,
        drafts: mergedDrafts,
        files: heldFiles,
        recentFiles,
        fn: nextAttachN,
        n: nextPasteN,
      }
      let localOut = JSON.stringify({ ...keepLocal, pastes: heldPastes })
      if (localOut.length > STORE_MAX) localOut = JSON.stringify({ ...keepLocal, pastes: [] })
      localStore.set(DRAFT_STORE, localOut)
    }
  }

  // 2. Keep sensitive sent command history and pending sends in tab sessionStorage only,
  //    together with any long pastes and attachments they reference so terminal history
  //    resend after reload expands back to the original text and file paths.
  if (Object.keys(sent).length === 0 && historyBySession.size === 0) {
    tabStore.remove(STORE)
    return
  }
  const tabTexts: string[] = []
  for (const list of historyBySession.values()) {
    for (const h of list) tabTexts.push(h)
  }
  for (const list of Object.values(sent)) {
    for (const item of list) {
      const m = item as { text?: string; shown?: string }
      if (m.text) tabTexts.push(m.text)
      if (m.shown) tabTexts.push(m.shown)
    }
  }
  const tabPastes = [...pastes].filter(([l]) => textUsesLabel(tabTexts, l))
  const tabFileTexts = [...tabTexts, ...tabPastes.map(([, v]) => v)]
  const tabFiles = [...attached.values()].filter((a) => textUsesLabel(tabFileTexts, a.label))
  const history = Object.fromEntries(historyBySession)
  const keepTab = { uid: owner, files: tabFiles, fn: attachN, n: pasteN }
  // (Too much for it: what was sent goes first, then the pastes, then history; never the files.)
  let out = JSON.stringify({ ...keepTab, pastes: tabPastes, sent, history })
  if (out.length > STORE_MAX) out = JSON.stringify({ ...keepTab, pastes: tabPastes, history })
  if (out.length > STORE_MAX) out = JSON.stringify({ ...keepTab, pastes: [], history })
  if (out.length > STORE_MAX) out = JSON.stringify({ ...keepTab, pastes: [] })
  tabStore.set(STORE, out)
}
// (A moment after typing stops, and at once as the page goes or is hidden.)
function saveSoon() {
  if (owner === null || authDisarmed) return
  clearTimeout(saveTimer)
  saveTimer = setTimeout(save, 400)
}
if (typeof window !== 'undefined') {
  window.addEventListener('pagehide', () => saveTimer !== undefined && (clearTimeout(saveTimer), save()))
  window.addEventListener('storage', (e) => {
    if (!e || e.key === null) {
      disarmForAuthChange()
      return
    }
    if (e.key === AUTH_EVENT) {
      const curUid = storageUser()
      const rawAuth = typeof e.newValue === 'string' ? e.newValue : readRawAuthEvent()
      if (owner !== null && !authDisarmed && curUid === owner && parseAuthEventUid(rawAuth) === owner) {
        savedAuthEvent = rawAuth
        sawStorageUser = true
        const saved = readSaved(localStore.get(DRAFT_STORE))
        if (saved && saved.uid === owner) mergeAttachmentsFromSaved(saved)
        return
      }
      disarmForAuthChange()
      return
    }
    if (owner === null || authDisarmed) return
    if (e.key !== userStorageKey(DRAFT_STORE, owner) && e.key !== userStorageKey(DRAFT_STORE)) return
    const saved = readSaved(e.newValue)
    if (!saved || saved.uid !== owner) return
    mergeAttachmentsFromSaved(saved)
    const incomingDrafts = saved.drafts ?? {}
    const changedKeys: string[] = []
    let anyPresenceChanged = false
    for (const [k, v] of Object.entries(incomingDrafts)) {
      if (touchedDrafts.has(k) || typeof v !== 'string' || !v) continue
      const prev = drafts.get(k) ?? ''
      if (prev !== v) {
        if (!drafts.has(k)) anyPresenceChanged = true
        drafts.set(k, v)
        changedKeys.push(k)
      }
    }
    for (const k of [...drafts.keys()]) {
      if (touchedDrafts.has(k)) continue
      if (typeof incomingDrafts[k] !== 'string' || !incomingDrafts[k]) {
        drafts.delete(k)
        anyPresenceChanged = true
        changedKeys.push(k)
      }
    }
    for (const k of changedKeys) notifyDraftKey(k)
    if (anyPresenceChanged) draftsChanged()
  })
}
export function hasAnyDraft(): boolean {
  for (const v of drafts.values()) if (v.trim()) return true
  for (const v of shown.values()) if (v.trim()) return true
  for (const v of replies.values()) if (v.trim()) return true
  return false
}
registerDraftCheck(hasAnyDraft)

// (A phone may stop a page in the background without a pagehide: kept as it goes there.)
if (typeof document !== 'undefined') {
  document.addEventListener('visibilitychange', () => document.hidden && saveTimer !== undefined && (clearTimeout(saveTimer), save()))
}
