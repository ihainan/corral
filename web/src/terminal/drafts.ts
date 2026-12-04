import { registerDraftCheck } from '../leaveGuard'
import { session as tabStore } from '../storage'
import { expandLabelsNormalized } from './sendText'

// The composer's memory: drafts by session, so one survives leaving the
// terminal page and coming back, and what was sent per session, to bring
// back; and the reply dialog's unsent answers. Any of them may hold secrets:
// drafts (with the pastes they hold), per-session terminal sent history, and
// messages sent whose fate is not known yet, are kept in this browser tab's
// own storage, so a reload keeps them and closing the tab ends them; the
// rest is in this page's memory only. A change of account ends all of it.
const drafts = new Map<string, string>()

export const getDraft = (session: string) => drafts.get(session) ?? ''
export function keepDraft(session: string, text: string) {
  const had = drafts.has(session)
  if (text) drafts.set(session, text)
  else drafts.delete(session)
  saveSoon()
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
export type Attached = { label: string; send: string; path: string; name: string; image: boolean; host: number; size?: number } // (size: as it went up, where known)
const ATTACHED_MAX = 200
const attached = new Map<string, Attached>()
let attachN = 0
export function keepAttached(a: Omit<Attached, 'label'>, label: (n: number) => string): Attached {
  const one = { ...a, label: label(++attachN) }
  attached.set(one.label, one)
  for (const old of attached.keys()) {
    if (attached.size <= ATTACHED_MAX) break
    if (old !== one.label && !inUse(old)) attached.delete(old)
  }
  saveSoon()
  return one
}
// The files a text holds, in the order it holds them (each once).
export function attachedIn(s: string): Attached[] {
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
  const text = normalized ? expandLabelsNormalized(s, pastes, 2 * max + (64 << 10)) : pastesExpanded(s, max)
  if (text === null) return null
  const other = attachedIn(text).find((a) => a.host !== host)
  if (other) return { other }
  for (const m of text.matchAll(label)) if (!attached.has(m[0])) return { lost: m[0] }
  return null
}
// The long pastes a text holds, in the order it holds them (each once): a
// card each over the box, to read it whole or take it out.
export function pastesIn(s: string): { label: string; text: string }[] {
  const at: [number, { label: string; text: string }][] = []
  for (const [label, text] of pastes) {
    const i = s.indexOf(label)
    if (i >= 0) at.push([i, { label, text }])
  }
  return at.sort((x, y) => x[0] - y[0]).map(([, p]) => p)
}
export function keepPaste(text: string, label: (n: number) => string): string {
  const l = label(++pasteN)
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
  const t = pastesExpanded(s, max)
  return t === null ? null : expandLabels(t, new Map([...attached].map(([l, a]) => [l, a.send])), max)
}
// Normalized UTF-8 byte-capped variant for the chat page: normalizes chunks
// with normalizeSendText before checking maxBytes, so inputs that shrink into
// the 100 KiB limit after normalization (e.g. CRLF, U+2028, or stripped
// control chars in raw drafts or previously saved pastes) are never rejected.
export function expandPastesNormalized(s: string, maxBytes: number): string | null {
  const t = expandLabelsNormalized(s, pastes, 2 * maxBytes + (64 << 10))
  return t === null ? null : expandLabelsNormalized(t, new Map([...attached].map(([l, a]) => [l, a.send])), maxBytes)
}
const LINE_BREAK_CHAR = /[\n\r\v\f\u0085\u2028\u2029]/
function isolateClaudePictures(s: string): string {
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
// start) ends the memory of the one before, and brings back what this tab
// kept for this one (nothing for anyone else).
const STORE = 'corral.drafts'
const STORE_MAX = 2_000_000 // characters; past it the pastes are not kept
let owner: number | null = null
let saveTimer: ReturnType<typeof setTimeout> | undefined
export function draftsFor(uid: number | null) {
  if (uid === owner) return
  clearTimeout(saveTimer)
  saveTimer = undefined
  drafts.clear()
  replies.clear()
  pastes.clear()
  attached.clear()
  shown.clear()
  historyBySession.clear()
  sent = {}
  owner = uid
  let saved: {
    uid?: number
    drafts?: Record<string, string>
    pastes?: [string, string][]
    n?: number
    files?: Attached[]
    fn?: number
    sent?: Record<string, unknown>
    history?: Record<string, unknown>
  } | null = null
  try {
    saved = JSON.parse(tabStore.get(STORE) ?? 'null')
  } catch {
    saved = null
  }
  if (uid === null || !saved || saved.uid !== uid) {
    tabStore.remove(STORE)
    draftsChanged()
    return
  }
  for (const [k, v] of Object.entries(saved.drafts ?? {})) if (typeof v === 'string' && v) drafts.set(k, v)
  for (const p of saved.pastes ?? []) if (Array.isArray(p) && typeof p[0] === 'string' && typeof p[1] === 'string') pastes.set(p[0], p[1])
  if (Number.isInteger(saved.n)) pasteN = Math.max(pasteN, saved.n as number)
  for (const a of saved.files ?? [])
    if (a && typeof a.label === 'string' && typeof a.send === 'string' && typeof a.path === 'string' && typeof a.name === 'string' && typeof a.host === 'number')
      attached.set(a.label, { label: a.label, send: a.send, path: a.path, name: a.name, image: !!a.image, host: a.host })
  if (Number.isInteger(saved.fn)) attachN = Math.max(attachN, saved.fn as number)
  for (const [k, v] of Object.entries(saved.sent ?? {})) if (Array.isArray(v) && v.length) sent[k] = v
  for (const [k, v] of Object.entries(saved.history ?? {})) {
    if (!k || !Array.isArray(v)) continue
    const items = v.filter((s): s is string => typeof s === 'string' && !!s.trim()).slice(-HISTORY_MAX)
    if (items.length) historyBySession.set(k, items)
  }
  draftsChanged()
}
function save() {
  saveTimer = undefined
  if (owner === null) return
  if (drafts.size === 0 && Object.keys(sent).length === 0 && historyBySession.size === 0) return tabStore.remove(STORE)
  const held = [...pastes].filter(([l]) => inUse(l))
  // (Files: the ones a draft or what was sent holds — a message sent comes back from the history with its own.)
  const files = [...attached.values()].filter((a) => inUse(a.label))
  const history = Object.fromEntries(historyBySession)
  const keep = { uid: owner, drafts: Object.fromEntries(drafts), files, fn: attachN, n: pasteN }
  // (Too much for it: what was sent goes first, then the pastes, then history; never the files.)
  let out = JSON.stringify({ ...keep, pastes: held, sent, history })
  if (out.length > STORE_MAX) out = JSON.stringify({ ...keep, pastes: held, history })
  if (out.length > STORE_MAX) out = JSON.stringify({ ...keep, pastes: [], history })
  if (out.length > STORE_MAX) out = JSON.stringify({ ...keep, pastes: [] })
  tabStore.set(STORE, out)
}
// (A moment after typing stops, and at once as the page goes or is hidden.)
function saveSoon() {
  clearTimeout(saveTimer)
  saveTimer = setTimeout(save, 400)
}
if (typeof window !== 'undefined') {
  window.addEventListener('pagehide', () => saveTimer !== undefined && (clearTimeout(saveTimer), save()))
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
