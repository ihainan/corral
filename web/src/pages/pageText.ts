// Small pure helpers for the account, admin and recordings pages (ux1101 B4):
// what a host form lacks, how an audit entry and a time read. No React here,
// so they can be tested on their own.
import { formatList, getLang, hasKey, relTime, t, type I18nKey } from '../i18n'
import type { HostCapabilities, HostDiagnostics } from '../api'

const TMUX_SOCKET_NAME_RE = /^[A-Za-z0-9_.-]{1,64}$/
const TMUX_SOCKET_PATH_MAX_BYTES = 100
function hostTmuxSocketErrorKey(raw: string): I18nKey | null {
  const s = raw.trim()
  if (!s) return null
  if (s.startsWith('/')) {
    if (new TextEncoder().encode(s).length > TMUX_SOCKET_PATH_MAX_BYTES) return 'hostField.tmux_socket_too_long'
    if (/[\\,]/.test(s)) return 'hostField.tmux_socket_chars'
    if (/[\x00-\x1f\x7f-\x9f]/.test(s)) return 'hostField.tmux_socket'
    return null
  }
  if (s === '.' || s === '..' || s.startsWith('-') || !TMUX_SOCKET_NAME_RE.test(s)) {
    return 'hostField.tmux_socket'
  }
  return null
}

export interface FormattedVersionInfo {
  display: string
  copy: string
  fullCommit: string | null
}

// Join version and commit without duplicating the commit when the version
// string already embeds it (e.g. "v0.2.0-workbench-20261213-115350-a7447430").
// When the build provides a longer commit than the prefix embedded in the
// version string (e.g. 8-char prefix in version vs 12-char commit), keep
// display deduplicated while preserving the full commit in copy & fullCommit.
export function formatVersionInfo(version?: string, commit?: string): FormattedVersionInfo {
  const v = (version || '').trim() || 'dev'
  const c = (commit || '').trim()
  if (!c || c === 'unknown') return { display: v, copy: v, fullCommit: null }
  const vLow = v.toLowerCase()
  const cLow = c.toLowerCase()
  if (vLow.includes(cLow)) return { display: v, copy: v, fullCommit: null }
  const short = cLow.slice(0, 7)
  if (short.length >= 7 && vLow.includes(short)) {
    return { display: v, copy: `${v} (${c})`, fullCommit: c }
  }
  const joined = `${v} (${c})`
  return { display: joined, copy: joined, fullCommit: null }
}

export function formatVersionWithCommit(version?: string, commit?: string): string {
  return formatVersionInfo(version, commit).display
}

// The host form, as the server checks it (internal/web/api_hosts.go
// validateHost), in the form's order: every field at fault at once, each
// with its message's key. The server's own answer stays the last word (a
// key that is no longer there, a jump host that cannot be one).
export type HostFormValues = { name: string; address: string; port: string; username: string; auth: string; credentialId: number | null; password?: string; hadPassword?: boolean; tmuxSocket?: string }
const HOSTNAME = /^[A-Za-z0-9_]([A-Za-z0-9._-]{0,251}[A-Za-z0-9_])?$/
export function hostFormErrors(v: HostFormValues): [field: string, key: I18nKey][] {
  const out: [string, I18nKey][] = []
  const name = v.name.trim()
  if ([...name].length > 64) out.push(['name', 'hostField.name']) // (left empty: the address, as the server names it)
  const addr = v.address.trim().replace(/^\[|\]$/g, '')
  if (!HOSTNAME.test(addr) && !addr.includes(':')) out.push(['address', 'hostField.address'])
  const port = v.port === '' ? 22 : Number(v.port)
  if (!(Number.isInteger(port) && port >= 1 && port <= 65535)) out.push(['port', 'host.portInvalid'])
  // (As the server's: Go's \s is ASCII white space only; 255 characters, not UTF-16 units.)
  const user = v.username.trim()
  if (!user) out.push(['username', 'hostField.usernameEmpty'])
  else if ([...user].length > 255 || /[ \t\n\v\f\r\x00-\x1f\x7f]/.test(user)) out.push(['username', 'hostField.username'])
  if (v.auth === 'key' && v.credentialId === null) out.push(['credential_id', 'hostField.credential_id'])
  // (A password to save, none kept before: one must be given — review.)
  if (v.auth === 'password' && v.password !== undefined && !v.password && !v.hadPassword) out.push(['password', 'hostField.password'])
  if (v.tmuxSocket) {
    const sockErr = hostTmuxSocketErrorKey(v.tmuxSocket)
    if (sockErr) out.push(['tmux_socket', sockErr])
  }
  return out
}

// Parse pasted SSH target strings such as "alice@example.com:2222",
// "ssh://alice@example.com:2222/", "alice@example.com", or "[::1]:2222".
export interface ParsedHostAddress {
  changed: boolean
  address: string
  username?: string
  port?: string
  strippedScheme: boolean
}

export function parseHostAddressInput(raw: string): ParsedHostAddress {
  let s = raw.trim()
  let strippedScheme = false
  if (/^ssh:\/\//i.test(s)) {
    s = s.replace(/^ssh:\/\//i, '').replace(/\/+$/, '')
    strippedScheme = true
  }
  const m = s.match(/^(?:([^@\s/]+)@)?(\[[0-9a-fA-F:]+\]|[^:\s/]+)(?::(\d{1,5}))?$/)
  if (!m) {
    if (strippedScheme && s) {
      return { changed: true, address: s.replace(/^\[|\]$/g, ''), strippedScheme }
    }
    return { changed: false, address: raw, strippedScheme: false }
  }
  const extractedUser = m[1] || undefined
  const extractedPort = m[3] || undefined
  if (!strippedScheme && !extractedUser && !extractedPort) {
    return { changed: false, address: raw, strippedScheme: false }
  }
  return {
    changed: true,
    address: m[2].replace(/^\[|\]$/g, ''),
    username: extractedUser,
    port: extractedPort,
    strippedScheme,
  }
}

export function addressSplitToastKey(
  parsed: Pick<ParsedHostAddress, 'username' | 'port'>,
): 'host.addressSplit' | 'host.addressSplitUser' | 'host.addressSplitPort' | null {
  if (parsed.username && parsed.port) return 'host.addressSplit'
  if (parsed.username) return 'host.addressSplitUser'
  if (parsed.port) return 'host.addressSplitPort'
  return null
}

// Disambiguate keys with identical names in <select> dropdowns by appending the
// last 8 characters of their SHA-256 fingerprint (or creation time if missing).
export function formatKeyOptionLabel(
  key: { name: string; fingerprint?: string; created_at?: number },
  allKeys?: { name: string }[],
): string {
  const fp = (key.fingerprint ?? '').trim()
  if (fp) {
    const body = fp.includes(':') ? fp.slice(fp.indexOf(':') + 1) : fp
    const suffix = body.length > 8 ? `…${body.slice(-8)}` : body
    return `${key.name} (${suffix})`
  }
  const dup = allKeys ? allKeys.filter((k) => k.name === key.name).length > 1 : false
  if (dup && key.created_at) {
    return `${key.name} (${shortDateTime(key.created_at)})`
  }
  return key.name
}

// Remove stale validation errors for the fields just edited or auto-split (048).
export function clearFieldErrors(
  prev: Record<string, string>,
  fields: readonly string[],
): Record<string, string> {
  let changed = false
  for (const f of fields) {
    if (f in prev) {
      changed = true
      break
    }
  }
  if (!changed) return prev
  const next = { ...prev }
  for (const f of fields) delete next[f]
  return next
}

// Widening a forwarded port's access scope to all signed-in users requires confirmation (D35).
export function needsPortShareConfirm(currentSharing: string, nextSharing: string): boolean {
  return currentSharing !== 'users' && nextSharing === 'users'
}

// Display name length check matching backend's len([]rune(strings.TrimSpace(s))) <= 64.
export const DISPLAY_NAME_MAX = 64

export function isDisplayNameTooLong(raw: string): boolean {
  return Array.from(raw.trim()).length > DISPLAY_NAME_MAX
}

// Build the delete-key confirmation copy (085 / D37).
// The frontend host snapshot is only an upfront hint — it must NOT block
// sending DELETE /api/credentials/:id, because the snapshot can be stale if
// another tab detached the key. The backend remains authoritative and returns
// 409 in_use when any host still references the key.
export function buildDeleteKeyConfirm<H extends { id?: number; name: string; auth: string; credential_id: number | null }>(opts: {
  keyId: number
  keyName: string
  hosts: H[] | null
  tr: (key: I18nKey, params?: Record<string, string | number>) => string
}): { title: string; body: string; usedCount: number | null; usedHosts: H[] } {
  const { keyId, keyName, hosts, tr } = opts
  const title = tr('keys.deleteTitle', { name: keyName })
  if (hosts === null) {
    return { title, body: tr('keys.deleteBodyUnknown'), usedCount: null, usedHosts: [] }
  }
  const used = hosts.filter((h) => h.auth === 'key' && h.credential_id === keyId)
  if (used.length === 0) {
    return { title, body: tr('keys.deleteBodyUnused'), usedCount: 0, usedHosts: [] }
  }
  const preview = used.slice(0, 3).map((h) => h.name)
  const previewText = formatList(preview)
  const hostList =
    used.length > 3
      ? tr('keys.deleteHostListMore', { hosts: previewText, n: used.length })
      : previewText
  return {
    title,
    body: tr(used.length === 1 ? 'keys.deleteBodyUsedOne' : 'keys.deleteBodyUsed', {
      n: used.length,
      hosts: hostList,
    }),
    usedCount: used.length,
    usedHosts: used,
  }
}

// Check whether the cached host list already contains exact host records for
// the host names returned by a 409 in_use response on key deletion.
export function snapshotMatchesInUseNames<H extends { id: number; name: string; auth: string; credential_id: number | null }>(
  keyId: number,
  returnedNames: readonly string[],
  hosts: readonly H[] | null,
): boolean {
  if (!hosts) return false
  const linked = hosts.filter((h) => h.auth === 'key' && h.credential_id === keyId)
  if (returnedNames.length === 0) return linked.length > 0
  if (linked.length !== returnedNames.length) return false
  const counts = new Map<string, number>()
  for (const h of linked) counts.set(h.name, (counts.get(h.name) ?? 0) + 1)
  for (const name of returnedNames) {
    const c = counts.get(name) ?? 0
    if (c <= 0) return false
    counts.set(name, c - 1)
  }
  return true
}

// Pair a 409 in_use response's host names with actual host objects (for links
// to /hosts/:id/edit), keeping any unresolved names as plain text fallbacks.
export function resolveInUseHosts<H extends { id: number; name: string; auth: string; credential_id: number | null }>(
  keyId: number,
  returnedNames: readonly string[],
  hosts: readonly H[] | null,
): { linked: H[]; unlinkedNames: string[] } {
  const list = hosts ?? []
  const byCred = list.filter((h) => h.auth === 'key' && h.credential_id === keyId)
  if (returnedNames.length === 0) {
    return { linked: byCred, unlinkedNames: [] }
  }
  const linked: H[] = []
  const usedIds = new Set<number>()
  const unlinkedNames: string[] = []
  for (const h of byCred) {
    linked.push(h)
    usedIds.add(h.id)
  }
  const coveredCounts = new Map<string, number>()
  for (const h of linked) coveredCounts.set(h.name, (coveredCounts.get(h.name) ?? 0) + 1)
  for (const name of returnedNames) {
    const have = coveredCounts.get(name) ?? 0
    if (have > 0) {
      coveredCounts.set(name, have - 1)
      continue
    }
    const byName = list.find((h) => h.name === name && !usedIds.has(h.id))
    if (byName) {
      linked.push(byName)
      usedIds.add(byName.id)
    } else {
      unlinkedNames.push(name)
    }
  }
  return { linked, unlinkedNames }
}

// What a connection check found (POST /api/hosts/test, /install-key): see
// host_check.go. stage: address, jump, connect, ssh, hostkey, auth; install
// and "verify:<stage>" for putting the key on; reason, a word of a fixed list.
export type HostCheck = {
  ok: boolean
  stage?: string
  reason?: string
  field?: string
  probe_status?: 'ok' | 'partial' | 'failed'
  probe_reason?: string
  fingerprint?: string
  expected?: string
  host_key_token?: string
  corrald_enabled?: boolean
  shared_account?: boolean
  login_tested: boolean
  open?: boolean
  installed?: 'added' | 'present'
  created_credential_id?: number
  generated_key_name?: string
  generated_public_key_fp?: string
  orphan_key_possible?: boolean
  operation_id?: string
  capabilities?: HostCapabilities
  diagnostics?: HostDiagnostics
  jump_host_id?: number
  jump_host_name?: string
  jump_hop?: 'jump' | 'target'
}

export interface SavedHostConnSnapshot {
  address: string
  port: string
  username: string
  auth: 'password' | 'key' | 'ask'
  credentialId: number | null
  jumpId: number | null
  tmuxSocket?: string
}

// Reports whether the host edit form has unsaved connection changes compared
// with the saved host record in the database. Used to prevent Tools-tab remote
// write actions (herdr install, corrald, hooks) from targeting the old host A
// while the form displays unsaved host B (B21).
export function hasUnsavedHostConnectionChanges(
  saved: SavedHostConnSnapshot | null | undefined,
  current: SavedHostConnSnapshot & { password?: string },
): boolean {
  if (!saved) return false
  const normPort = (p: string) => (p.trim() === '' ? '22' : p.trim())
  const normAddr = (a: string) => a.trim().replace(/^\[|\]$/g, '')
  if (normAddr(saved.address) !== normAddr(current.address)) return true
  if (normPort(saved.port) !== normPort(current.port)) return true
  if (saved.username.trim() !== current.username.trim()) return true
  if (saved.auth !== current.auth) return true
  if (current.auth === 'key' && saved.credentialId !== current.credentialId) return true
  if (saved.jumpId !== current.jumpId) return true
  if ((saved.tmuxSocket ?? '').trim() !== (current.tmuxSocket ?? '').trim()) return true
  if (current.auth === 'password' && !!current.password) return true
  return false
}

// Reports whether the Add/Edit Host full-page form currently has unsaved edits
// (or newly generated keys not yet bound to a saved host). Used to register the
// form with registerDraftCheck so accidental leaves and automatic stale-page
// reloads never discard half-entered host settings.
export function hasUnsavedHostFormChanges(input: {
  editing: boolean
  loaded: boolean
  savedName?: string
  savedConn: SavedHostConnSnapshot | null | undefined
  initialCredentialId?: number | null
  name: string
  address: string
  port: string
  username: string
  auth: 'password' | 'key' | 'ask'
  credentialId: number | null
  jumpId: number | null
  tmuxSocket?: string
  password?: string
  generatedKeyCount?: number
  generatedKeyIds?: readonly number[]
}): boolean {
  if (!input.loaded) return false
  const boundCredId = input.editing && input.savedConn?.auth === 'key' ? input.savedConn.credentialId : null
  const unboundGeneratedCount = input.generatedKeyIds
    ? input.generatedKeyIds.filter((kid) => kid !== boundCredId).length
    : (input.generatedKeyCount ?? 0)
  if (unboundGeneratedCount > 0) return true
  if (input.editing) {
    if (!input.savedConn) return false
    if ((input.savedName ?? '').trim() !== input.name.trim()) return true
    return hasUnsavedHostConnectionChanges(input.savedConn, {
      address: input.address,
      port: input.port,
      username: input.username,
      auth: input.auth,
      credentialId: input.credentialId,
      jumpId: input.jumpId,
      tmuxSocket: input.tmuxSocket,
      password: input.password,
    })
  }
  const normPort = input.port.trim()
  const initialCredentialId = input.initialCredentialId ?? null
  return (
    input.name.trim() !== '' ||
    input.address.trim() !== '' ||
    (normPort !== '' && normPort !== '22') ||
    input.username.trim() !== '' ||
    input.auth !== 'key' ||
    (input.auth === 'key' && input.credentialId !== initialCredentialId) ||
    !!input.password ||
    input.jumpId !== null ||
    (input.tmuxSocket ?? '').trim() !== ''
  )
}

// Secondary status text for a connection check whose SSH login succeeded but
// whose remote environment probe timed out, failed, or only completed partially (B23).
export function probeStatusText(c: HostCheck): string | null {
  if (!c.ok || !c.login_tested) return null
  if (c.probe_status === 'failed') {
    if (c.probe_reason === 'timeout') return t('host.check.probeFailedTimeout')
    if (c.probe_reason === 'busy') return t('host.check.probeFailedBusy')
    return t('host.check.probeFailed')
  }
  if (c.probe_status === 'partial') {
    if (c.probe_reason === 'timeout') return t('host.check.probePartialTimeout')
    return t('host.check.probePartial')
  }
  return null
}

// A check's finding in words. auth: how the form signs in (a refusal is of
// the password, or of the key).
export function checkText(c: HostCheck, auth: 'password' | 'key' | 'ask', detail = true): string {
  if (c.ok) {
    if (c.installed) return t(c.installed === 'present' ? 'host.install.present' : 'host.install.added')
    if (c.open) return t('host.check.open')
    return t(c.login_tested ? 'host.check.ok' : 'host.check.okNoLogin')
  }
  let stage = c.stage ?? ''
  let verify = false
  if (stage.startsWith('verify:')) {
    verify = true
    stage = stage.slice('verify:'.length)
  }
  const reason = c.reason ?? ''
  const k = (s: string) => (hasKey(s) ? t(s as I18nKey) : '')
  let said = ''
  if (stage === 'auth' && (reason === 'refused' || reason === 'not_offered')) said = k(`host.check.auth.${reason}.${c.field === 'install_password' ? 'password' : auth === 'key' ? 'key' : 'password'}`)
  // (An address the guard refuses: in the words opening a terminal says it in.)
  if (stage === 'address' && reason === 'forbidden_loopback') said = t('error.target_forbidden_loopback')
  if (stage === 'address' && reason === 'forbidden') said = t('error.target_forbidden')
  if (!said && stage === 'jump' && c.jump_hop) {
    // Specific jump-host failure reasons (key_changed, auth_failed, forbidden, etc.) stay generic to the jump host;
    // transport failures (refused, timeout, dns, unreachable, handshake, etc.) distinguish hop 1 vs hop 2.
    said = k(`host.check.jump.${c.jump_hop}.${reason}`) || k(`host.check.jump.${reason}`) || k(`host.check.jump.${c.jump_hop}`)
  }
  if (!said) said = k(`host.check.${stage}.${reason}`) || k(`host.check.${stage}`) || t('host.check.other')
  if (detail && stage === 'hostkey' && c.expected) said += ' ' + t('host.check.hostkeyDetail', { expected: c.expected, got: c.fingerprint ?? '' })
  return verify ? t('host.install.verifyFailed', { why: said }) : said
}

// An audit entry's action in words ("convo.screen" → "智能体：读取屏幕"); one
// without a translation falls back to "其他操作" / "Other action" while the raw
// action key stays available in tooltip and raw data.
export function auditAction(action: string): string {
  const k = 'auditAction.' + action
  return hasKey(k) ? t(k as I18nKey) : t('auditAction.other')
}

const INTERNAL_AUDIT_KEYS = new Set(['start'])

function auditEnumLabel(group: string, raw: string): string | null {
  const key = `auditVal.${group}.${raw}`
  return hasKey(key) ? t(key as I18nKey) : null
}

function localizeAuditValue(k: string, v: unknown, whole: boolean): string {
  if (k === 'seconds' && typeof v === 'number') return durationText(v)
  if (k === 'bytes' && typeof v === 'number') return sizeText(v)
  if (k === 'expires_at' && typeof v === 'number') return shortDateTime(v)
  if (typeof v === 'boolean') return t(v ? 'auditDetail.yes' : 'auditDetail.no')
  if (typeof v === 'string') {
    let mapped: string | null = null
    if (k === 'outcome' || k === 'result' || k === 'installed') mapped = auditEnumLabel('outcome', v)
    else if (k === 'state') mapped = auditEnumLabel('state', v)
    else if (k === 'kind' || k === 'persistence' || k === 'fallback') mapped = auditEnumLabel('kind', v)
    else if (k === 'mode') mapped = auditEnumLabel('mode', v)
    else if (k === 'role') mapped = auditEnumLabel('role', v)
    else if (k === 'placement') mapped = auditEnumLabel('placement', v)
    else if (k === 'open') mapped = auditEnumLabel('open', v)
    else if (k === 'phase') mapped = auditEnumLabel('phase', v)
    else if (k === 'reason') mapped = auditEnumLabel('reason', v)
    if (mapped) return mapped
    if (LONG_ID.test(v) && !whole) return v.slice(0, 8)
    return v
  }
  return JSON.stringify(v)
}

export function auditRawText(e: { action: string; target?: string; detail?: Record<string, unknown> | null }): string {
  const lines: string[] = [`action: ${e.action}`]
  if (e.target) lines.push(`target: ${e.target}`)
  if (e.detail && Object.keys(e.detail).length > 0) {
    lines.push(JSON.stringify(e.detail, null, 2))
  }
  return lines.join('\n')
}

const HEX_ID = /^[0-9a-f]{32}$/
// Session ids in the entries shown, to the host each was opened on (the
// target of an entry that names the host, and the session in its details).
export function sessionHosts(entries: { target: string; detail?: Record<string, unknown> | null }[]): Map<string, string> {
  const m = new Map<string, string>()
  for (const e of entries) {
    const s = e.detail?.session
    if (typeof s === 'string' && e.target && !HEX_ID.test(e.target)) m.set(s, e.target.replace(/ \(.*\)$/, ''))
  }
  return m
}
// An entry's target as read: a session id becomes its host where the page
// knows it, else its first eight characters (the whole in a title).
export function auditTarget(target: string, hosts: Map<string, string>): string {
  if (!HEX_ID.test(target)) return target
  return hosts.get(target) ?? target.slice(0, 8) + '…'
}
// An entry's details as "key: value" pairs, one a line, in words where the
// key is known (pages-1105 3.2): "时长：26 秒", a session's long id cut to
// its first eight (the whole stays in the entry's own text); long values cut.
const LONG_ID = /^(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i
// whole: values as they are, ids and all (an entry opened, its title: what
// can be copied whole — review cd07bb9), the keys still in words.
export function auditDetail(detail: Record<string, unknown> | null | undefined, whole = false): string[] {
  if (!detail) return []
  return Object.entries(detail)
    .filter(([k]) => !INTERNAL_AUDIT_KEYS.has(k))
    .map(([k, v]) => {
      const key = 'auditKey.' + k
      let s = localizeAuditValue(k, v, whole)
      if (s.length > 80 && !whole) s = s.slice(0, 79) + '…'
      return (hasKey(key) ? t(key as I18nKey) : k) + t('auditDetail.sep') + s
    })
}
// (A size in words, as the files panel says it.)
function sizeText(n: number): string {
  const units = ['B', 'KB', 'MB', 'GB']
  let i = 0
  let x = n
  while (x >= 1024 && i < units.length - 1) {
    x /= 1024
    i++
  }
  return (i === 0 ? String(x) : x.toFixed(x < 10 ? 1 : 0)) + ' ' + units[i]
}

// A time as a list shows it: "3 分钟前" within a day, then the date and the
// time of day ("10-28 14:05", the year too when it is not this one).
export function whenText(unix: number, now = Date.now()): string {
  if (!unix || now / 1000 - unix < 86400) return relTime(unix)
  const d = new Date(unix * 1000)
  const pad = (n: number) => String(n).padStart(2, '0')
  const day = `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
  const year = d.getFullYear() !== new Date(now).getFullYear() ? d.getFullYear() + '-' : ''
  return `${year}${day} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

// A length of time in words: "13 小时 10 分", "4 分 12 秒", "12 秒".
export function durationText(secs: number): string {
  const s = Math.max(0, Math.floor(secs))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  if (h > 0) return t('dur.hm', { h, m })
  if (m > 0) return t('dur.ms', { m, s: s % 60 })
  return t('dur.s', { s })
}

// A day's heading in a list grouped by day: "今天", "昨天", else the date
// ("11月3日", the year too when it is not this one) — by this device's days.
export function dayHeading(unix: number, now = new Date()): string {
  const d = new Date(unix * 1000)
  const day = (x: Date) => new Date(x.getFullYear(), x.getMonth(), x.getDate()).getTime()
  const diff = Math.round((day(now) - day(d)) / 86400000)
  if (diff === 0) return t('day.today')
  if (diff === 1) return t('day.yesterday')
  return new Intl.DateTimeFormat(getLang(), d.getFullYear() === now.getFullYear() ? { month: 'short', day: 'numeric' } : { year: 'numeric', month: 'short', day: 'numeric' }).format(d)
}

// Items in order, grouped by the day (this device's) each is of; each day once.
export function byDay<T>(items: T[], at: (x: T) => number): { key: string; heading: string; items: T[] }[] {
  const out: { key: string; heading: string; items: T[] }[] = []
  for (const x of items) {
    const d = new Date(at(x) * 1000)
    const key = `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`
    const last = out[out.length - 1]
    if (last && last.key === key) last.items.push(x)
    else out.push({ key, heading: dayHeading(at(x)), items: [x] })
  }
  return out
}

// The start of a span of days back from today, by this device's days (unix
// seconds): "today" its midnight, "7d" the midnight six days before…; 0: all.
export type DaySpan = 'all' | 'today' | '7d' | '30d'
export function spanFrom(span: DaySpan, now = new Date()): number {
  if (span === 'all') return 0
  const back = span === 'today' ? 0 : span === '7d' ? 6 : 29
  return Math.floor(new Date(now.getFullYear(), now.getMonth(), now.getDate() - back).getTime() / 1000)
}

// A time of day, for a row under its day's heading: "14:05".
export function clockText(unix: number): string {
  const d = new Date(unix * 1000)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

// A compact local timestamp ("12-01 14:05", with year when not this year),
// suitable for both past and future timestamps such as invite expiration.
export function shortDateTime(unix: number, now = Date.now()): string {
  if (!unix) return '—'
  const d = new Date(unix * 1000)
  const pad = (n: number) => String(n).padStart(2, '0')
  const day = `${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
  const year = d.getFullYear() !== new Date(now).getFullYear() ? d.getFullYear() + '-' : ''
  return `${year}${day} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

// Local calendar date bounds [from, to) in unix seconds for YYYY-MM-DD inputs.
// End date is inclusive of that whole local day (to = next day's local midnight).
export function dateRangeBounds(fromDate: string, toDate: string): { from: number; to: number } {
  const parse = (s: string): [number, number, number] | null => {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s.trim())
    if (!m) return null
    return [Number(m[1]), Number(m[2]) - 1, Number(m[3])]
  }
  const f = parse(fromDate)
  const e = parse(toDate)
  const from = f ? Math.floor(new Date(f[0], f[1], f[2], 0, 0, 0, 0).getTime() / 1000) : 0
  const to = e ? Math.floor(new Date(e[0], e[1], e[2] + 1, 0, 0, 0, 0).getTime() / 1000) : 0
  return { from, to }
}

// Export filename carrying today's local date (or the chosen date range).
export function auditExportFilename(fromDate: string, toDate: string, now = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  const today = `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`
  if (fromDate && toDate) {
    return fromDate === toDate ? `corral-audit-${fromDate}.csv` : `corral-audit-${fromDate}_${toDate}.csv`
  }
  if (fromDate) return `corral-audit-from-${fromDate}.csv`
  if (toDate) return `corral-audit-to-${toDate}.csv`
  return `corral-audit-${today}.csv`
}

export function sessionModeKey(persistence: string): I18nKey {
  if (persistence === 'tmux') return 'admin.sessions.mode.tmux'
  if (persistence === 'herdr') return 'admin.sessions.mode.herdr'
  return 'admin.sessions.mode.none'
}

export function adminSessionModeText(s: { persistence: string; mux_session?: string }): string {
  const mux = (s.mux_session ?? '').trim()
  if (s.persistence === 'tmux') {
    return mux ? `${t('admin.sessions.mode.tmux')} · ${mux}` : t('admin.sessions.mode.tmux')
  }
  if (s.persistence === 'herdr') {
    if (!mux || mux === 'default') return `${t('admin.sessions.mode.herdr')} · ${t('newAgent.sessionDefault')}`
    const name = /^\d+$/.test(mux) ? t('newAgent.sessionNumbered', { n: mux }) : mux
    return `${t('admin.sessions.mode.herdr')} · ${name}`
  }
  return t('admin.sessions.mode.none')
}

export function adminEndSessionCopy(s: {
  username: string
  user_display_name?: string
  host_name: string
  persistence: string
  mux_session?: string
  state?: string
}): { title: string; body: string; confirmLabel: string } {
  const user = s.user_display_name || s.username
  const host = s.host_name
  const mux = (s.mux_session ?? '').trim()
  const reconnecting = s.state === 'reconnecting'
  if (s.persistence === 'tmux') {
    if (reconnecting) {
      return {
        title: mux
          ? t('admin.sessions.endConfirmTitleReconnectingTmux', { name: mux })
          : t('admin.sessions.endConfirmTitleReconnectingTmuxUnnamed'),
        body: mux
          ? t('admin.sessions.endConfirmBodyReconnectingTmux', { user, host, name: mux })
          : t('admin.sessions.endConfirmBodyReconnectingTmuxUnnamed', { user, host }),
        confirmLabel: t('admin.sessions.closeCorralOnly'),
      }
    }
    if (mux) {
      return {
        title: t('admin.sessions.endConfirmTitleTmux', { name: mux }),
        body: t('admin.sessions.endConfirmBodyTmux', { user, host, name: mux }),
        confirmLabel: t('admin.sessions.endTmux'),
      }
    }
    return {
      title: t('admin.sessions.endConfirmTitleTmuxUnnamed'),
      body: t('admin.sessions.endConfirmBodyTmuxUnnamed', { user, host }),
      confirmLabel: t('admin.sessions.endTmux'),
    }
  }
  if (s.persistence === 'herdr') {
    if (reconnecting) {
      const named = mux && mux !== 'default'
      return {
        title: named
          ? t('admin.sessions.endConfirmTitleReconnectingHerdr', { name: mux })
          : t('admin.sessions.endConfirmTitleReconnectingHerdrDefault'),
        body: named
          ? t('admin.sessions.endConfirmBodyReconnectingHerdr', { user, host, name: mux })
          : t('admin.sessions.endConfirmBodyReconnectingHerdrDefault', { user, host }),
        confirmLabel: t('admin.sessions.closeCorralOnly'),
      }
    }
    if (!mux || mux === 'default') {
      return {
        title: t('admin.sessions.endConfirmTitleHerdrDefault'),
        body: t('admin.sessions.endConfirmBodyHerdrDefault', { user, host }),
        confirmLabel: t('admin.sessions.stopHerdr'),
      }
    }
    return {
      title: t('admin.sessions.endConfirmTitleHerdr', { name: mux }),
      body: t('admin.sessions.endConfirmBodyHerdr', { user, host, name: mux }),
      confirmLabel: t('admin.sessions.stopHerdr'),
    }
  }
  return {
    title: t('admin.sessions.endConfirmTitlePlain'),
    body: t('admin.sessions.endConfirmBodyPlain', { user, host }),
    confirmLabel: t('admin.sessions.end'),
  }
}

export const USERS_PAGE_SIZE = 20

export function sliceUsers<T>(
  users: T[],
  visibleCount: number,
): { items: T[]; hasMore: boolean; total: number } {
  const cap = Math.max(USERS_PAGE_SIZE, visibleCount)
  return {
    items: users.slice(0, cap),
    hasMore: users.length > cap,
    total: users.length,
  }
}

export const INVITES_PAGE_SIZE = 20

// Visible slice of admin invites: default shows only active ("unused") invites;
// "showAll" shows all statuses ordered newest-first. Both modes paginate 20 at a time.
export function sliceInvites<T extends { status: string }>(
  invites: T[],
  showAll: boolean,
  visibleCount: number,
): { items: T[]; hasMore: boolean; unusedCount: number } {
  const unusedCount = invites.reduce((n, i) => n + (i.status === 'unused' ? 1 : 0), 0)
  const list = showAll ? invites : invites.filter((i) => i.status === 'unused')
  const cap = Math.max(INVITES_PAGE_SIZE, visibleCount)
  return { items: list.slice(0, cap), hasMore: list.length > cap, unusedCount }
}

export function inviteCountBadgeText(
  showAll: boolean,
  totalCount: number | null,
  unusedCount: number | null,
): string | null {
  if (!showAll) {
    return unusedCount !== null ? t('admin.invites.unusedCount', { n: unusedCount }) : null
  }
  if (totalCount === null) return null
  if (unusedCount !== null) {
    return t('admin.invites.allCountWithUnused', { total: totalCount, unused: unusedCount })
  }
  return t('admin.invites.allCount', { total: totalCount })
}

export type LocalLoginMode = 'all' | 'admins' | 'off'

export function userPasswordAllowed(
  u: { has_password: boolean; role?: 'admin' | 'member' },
  localLogin: LocalLoginMode = 'all',
): boolean {
  if (!u.has_password) return false
  if (localLogin === 'off') return false
  if (localLogin === 'admins' && u.role !== 'admin') return false
  return true
}

export function userSignInSummary(
  u: { has_password: boolean; role?: 'admin' | 'member'; totp?: boolean; sso?: unknown[] },
  localLogin: LocalLoginMode = 'all',
): string {
  const hasSSO = !!u.sso?.length
  const pwAllowed = userPasswordAllowed(u, localLogin)
  const parts: string[] = []
  if (pwAllowed && hasSSO) {
    parts.push(t('admin.detail.methodPassword'), 'SSO')
  } else if (hasSSO) {
    parts.push(t('admin.state.ssoOnly'))
  } else if (pwAllowed) {
    parts.push(t('admin.state.password'))
  } else {
    parts.push(t('admin.state.passwordDisabled'))
  }
  if (u.totp) {
    parts.push(t('admin.state.twoStep'))
  }
  return parts.join(' · ')
}

// Display name for an audit entry's actor: deleted users render with the
// preserved original username so reused usernames never conflate old records.
export function auditUserLabel(e: { username: string; user_deleted?: boolean }): string {
  if (e.user_deleted) return t('audit.deletedUser', { name: e.username || '—' })
  return e.username || '—'
}

// Human-readable login method summary for a user (password, SSO, or both),
// taking the active CORRAL_LOCAL_LOGIN policy into account.
export function userAuthMethodsText(
  u: { has_password: boolean; role?: 'admin' | 'member'; sso?: unknown[] },
  localLogin: LocalLoginMode = 'all',
): string {
  const hasSSO = !!u.sso?.length
  const pwAllowed = userPasswordAllowed(u, localLogin)
  if (pwAllowed && hasSSO) return t('admin.detail.methodBoth')
  if (hasSSO) return t('admin.detail.methodSSO')
  if (pwAllowed) return t('admin.detail.methodPassword')
  return t('admin.detail.methodDisabled')
}

// Human-readable duration for read-only login timeout policy values.
export function formatPolicyDuration(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  if (s >= 86400) {
    const d = Math.floor(s / 86400)
    const h = Math.floor((s % 86400) / 3600)
    return h > 0 ? t('dur.dh', { d, h }) : t('dur.d', { d })
  }
  if (s >= 3600) {
    const h = Math.floor(s / 3600)
    const m = Math.floor((s % 3600) / 60)
    return m > 0 ? t('dur.hm', { h, m }) : t('dur.h', { h })
  }
  if (s >= 60) return t('dur.m', { m: Math.floor(s / 60) })
  return t('dur.s', { s })
}
