import { useContext, useEffect, useRef, useState } from 'react'
import { ShowTerminal } from './showTerminal'
import { ApiError, errorText } from '../api'
import { isCorraldUnknownResult } from '../corraldLogic'
import { isPaneOwnershipErrorCode } from './busyCode'
import { t } from '../i18n'
import { registerDraftCheck } from '../leaveGuard'
import { Markdown } from './markdown'
import { askOptionMatches, askQuestionMatches, readAskScreen, sameWords, type AskScreen, type ScreenOption } from './askScreen'
import { choiceText, lasting } from './askText'
import type { ConvoAsk, ConvoTool } from './conversation'
import type { ReplyTarget } from './ReplyDialog'
import { Filled, MaybeSent, NotAsShown, ownOK, ownWords, planChange, questionOwn } from './ownWords'
import { normalizeInlineText } from './sendText'
import { withAlive } from './steadyReply'

// The card of a question of Claude Code's (AskUserQuestion) or a plan it
// puts to the person, drawn from what its log says it asked, where the
// screen shows that very question: answered there one question at a time,
// key by key, each key sent only on the screen read just before it (the
// gateway checks that, on the host), each read again after until it shows
// what the key was to do. A key whose fate is not known stops it all.

type Screen = {
  text: string
  digest: string
  cut?: boolean
  instance_id?: string
  instance_status?: string
  prompt_kind?: string
}
type Q = Extract<AskScreen, { kind: 'question' }>
type AskLog = { call: ConvoTool; index: number }

// Which of the call's questions the screen shows: the same words, the
// same choices in the same order, ticks or not as asked; else none (the
// card that reads the screen is shown instead). When the prompt scrolled on
// a narrow pane (s.partial), match by the visible choices' numbers and
// labels, and require a unique match across all questions in the call.
export function askOn(call: ConvoTool | undefined, s: AskScreen): number {
  if (!call || call.name !== 'AskUserQuestion' || call.done || !call.asks?.length || s.kind !== 'question') return -1
  const asks = call.asks
  if (asks.some((a) => a.cut)) return -1
  if (s.tabs.length > 0) {
    const allHaveHeader = asks.every((a) => !!a.header?.trim())
    if (s.tabWrapped && !allHaveHeader) return -1
    if (s.tabs.length !== asks.length || s.tabs.some((tab, i) => !!asks[i].header && tab.label.trim() !== asks[i].header!.trim())) return -1
  }
  if (s.tabs.length === 0 && (!s.partial || !!s.question) && !s.arrowTab && asks.length !== 1) return -1
  const matchesAsk = (a: ConvoAsk) => {
    if (s.tabs.length === 0 && s.header && a.header && s.header.trim() !== a.header.trim()) return false
    if (!!a.multi !== s.multi) return false
    if ((!s.partial || !!s.question) && !askQuestionMatches(s, a.question)) return false
    const wantOwn = a.options.length + 1
    const lastOpt = s.options[s.options.length - 1]
    let ownN: number | undefined
    if (s.own !== undefined) {
      if (s.own === wantOwn) {
        ownN = wantOwn
      } else if (!s.partial && s.options.length === a.options.length) {
        // Real last option matched a heuristic (e.g. ticked row before Submit
        // in a synthetic multi-select with no own row); match all options as-is.
        ownN = undefined
      } else {
        return false
      }
    } else if (lastOpt && lastOpt.n === wantOwn && s.tailDraft !== undefined && (s.partial || s.options.length === wantOwn)) {
      ownN = wantOwn
    }
    const shown = ownN !== undefined ? s.options.filter((o) => o.n !== ownN) : s.options
    const labels = a.options.map((o) => o.label)
    const optOK = (o: (typeof shown)[number], asked: ConvoAsk['options'][number]) =>
      askOptionMatches(o, asked, { beside: s.beside, partial: s.partial, screenCols: s.screenCols, allLabels: labels })
    if (s.partial) {
      return shown.length > 0 && shown.length <= a.options.length && shown.every((o) => o.n >= 1 && o.n <= a.options.length && optOK(o, a.options[o.n - 1]))
    }
    return shown.length === a.options.length && shown.every((o, i) => o.n === i + 1 && optOK(o, a.options[i]))
  }
  if (s.activeTab !== undefined) {
    if (s.activeTab < 0 || s.activeTab >= asks.length) return -1
    return matchesAsk(asks[s.activeTab]) ? s.activeTab : -1
  }
  const matches: number[] = []
  asks.forEach((a, i) => {
    if (matchesAsk(a)) matches.push(i)
  })
  if (matches.length !== 1) return -1
  // (Two questions alike: which one this is cannot be told.)
  if (s.question && asks.filter((a) => (!s.header || !a.header || s.header.trim() === a.header.trim()) && askQuestionMatches(s, a.question)).length !== 1) return -1
  return matches[0]
}

const flat = (x: string) => x.replace(/\s+/g, ' ').trim()

// A question of Claude Code's as its screen alone shows it, for where its
// log does not have it yet: in auto mode Claude Code writes the call (and
// what it said before it) to its log only once it is answered. Its words
// and choices as drawn (a label wrapped under it read with its
// description); the keys still answer only the screen read just before
// each, as for one from the log. One of several (tabs): the one shown.
// None where "Type something" is not the one last choice (the card numbers
// the rest 1… as drawn). Its id: what it shows that stays while it is
// answered, so another question, alike or not, is another card (its ticks,
// its words, not carried over).
// review528-3/4
export function screenCall(s: Q): ConvoTool | undefined {
  if (s.partial || s.own === undefined || s.own !== s.options.length) return undefined
  const realOpts = s.options.filter((o) => o.n !== s.own)
  if (!realOpts.length) return undefined
  return {
    // (Not which tabs are answered, nor ticks, cursor, or mutable own-row draft: those change as it is answered. review529-1)
    id: 'screen:' + JSON.stringify([s.question, s.multi, s.tabs.map((x) => x.label), realOpts.map((o) => [o.label, o.desc ?? ''])]),
    name: 'AskUserQuestion',
    asks: [{ question: s.question, multi: s.multi, options: realOpts.map((o) => ({ label: o.label, ...(o.desc ? { description: o.desc } : {}) })) }],
  }
}

// The screen shows the same question as q (the same words, choices, ways).
// When backed by an unfinished log call, verify identity against the log via
// askOn so pane-width reflows (e.g. 71↔134 cols) or scrolling never cause a
// false mismatch while a real question change is still rejected.
const sameQ = (x: AskScreen, q: Q, log?: AskLog): x is Q =>
  x.kind === 'question' &&
  (log
    ? askOn(log.call, x) === log.index
    : sameWords(x.question, q.question) &&
      x.multi === q.multi &&
      x.beside === q.beside &&
      x.tabs.length === q.tabs.length &&
      x.tabs.every((tab, i) => tab.label.trim() === q.tabs[i].label.trim()) &&
      x.options.length === q.options.length &&
      x.options.every((o, i) => {
        const qo = q.options[i]
        if (o.n !== qo.n) return false
        if (q.own !== undefined && qo.n === q.own) return true
        return sameWords(o.label, qo.label) && sameWords(o.desc ?? '', qo.desc ?? '')
      }))
// (Descriptions too: two questions of the same words and first lines are
// told apart by them, between a key and the next read. review528-2. Not
// which tabs are answered: ticking a choice of many marks its own tab
// answered as it goes. Two of the same words, choices and descriptions
// both are not told apart.)

// (The plan's first line, shown on the screen too: that very plan.)
export function planOn(call: ConvoTool | undefined, s: AskScreen, text: string): boolean {
  if (!call || call.name !== 'ExitPlanMode' || call.done || s.kind !== 'plan') return false
  const first = (call.plan ?? '').split('\n').map((l) => flat(l.replace(/^#+\s*/, '').replace(/[`*_]/g, ''))).find(Boolean)
  return !first || flat(text.replace(/[`*_]/g, '')).includes(first)
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

class Unsure extends Error {}

// A refusal that pressed nothing: the gateway said so before any key went
// (the screen or the wait not as shown, the pane busy, the host not
// reached at all); anything else (no answer, cut off, signed out on the
// way back, another error) may have pressed it.
const refused = (e: unknown) =>
  e instanceof ApiError && !isCorraldUnknownResult(e) && ([400, 403, 404, 409, 429].includes(e.status) || (e.status === 502 && (e.code === 'host_error' || e.code === 'send_failed')))

const within = <T,>(p: Promise<T>, ms: number) => Promise.race([p, new Promise<never>((_, no) => setTimeout(() => no(new Unsure()), ms))])

// Keys, then the screen read again (now and then, for some three seconds
// in all) until it shows what they were to do; the screen it then shows.
// Not shown by then, or not read: not known what they did.
// pin: the prompt instance this answer began on. Every key of one answer is
// sent for it, so if another prompt (even one that reads the same) has taken
// its place between two keys, the gateway refuses instead of pressing on.
async function step(
  target: ReplyTarget,
  from: Screen,
  keys: string[],
  done: (s: AskScreen, raw: Screen) => boolean,
  pin?: string,
  choice?: string,
  abort?: (raw: Screen) => boolean,
): Promise<Screen> {
  const inst = pin || from.instance_id
  try {
    await target.reply({ digest: from.digest, ...(inst ? { instance_id: inst } : {}), keys, ...(choice ? { choice } : {}) })
  } catch (e) {
    if (isCorraldUnknownResult(e) || refused(e)) throw e
    throw new Unsure()
  }
  const until = Date.now() + 3500
  for (let i = 0; Date.now() < until; i++) {
    await sleep(i === 0 ? 150 : 250)
    let s: Screen
    try {
      s = await within(target.screen(), Math.max(200, until - Date.now()))
    } catch {
      throw new Unsure()
    }
    if (done(readAskScreen(s.text), s)) return s
    if (abort?.(s)) throw new NotAsShown()
  }
  throw new Unsure()
}

type Drive = (run: (now: Screen) => Promise<Screen | null>, opts?: { skipCooldown?: boolean }) => void

export interface AskSubmitGuard {
  canSubmit: () => boolean
  markSubmit: () => void
  reset?: () => void
}

// Whether a refusal code warrants showing a prominent "Answer in terminal"
// action because Corral cannot confirm prompt identity, cannot read the menu,
// or already sent partial keys/unknown outcome.
export function refusalNeedsTerminal(code: string): boolean {
  switch (code) {
    case 'cannot_verify':
    case 'menu_unreadable':
    case 'partial_sent':
    case 'typed_not_sent':
    case 'typed_check_failed':
    case 'corrald_unknown_result':
    case 'not_waiting':
      return true
    default:
      return false
  }
}

export function isRefusalRecorded(e: unknown): boolean {
  return e instanceof ApiError && e.extra?.refusal_recorded === true
}

// Append the transparency notice when the gateway confirms refusal evidence was
// captured, matching sentence punctuation cleanly in both Chinese and English.
export function appendRefusalRecorded(text: string, recorded: boolean): string {
  if (!recorded || !text) return text
  const note = t('reply.refusalRecorded')
  if (text.includes(note)) return text
  const trimmed = text.trimEnd()
  if (/[。！？.!?]$/.test(trimmed)) {
    const sep = /[。！？]$/.test(trimmed) ? '' : ' '
    return `${trimmed}${sep}${note}`
  }
  return `${trimmed}${t('reply.refusalRecordedSep')}${note}`
}

// Map a pre-send or mid-sequence refusal ApiError to its specific user-facing
// message. Only a genuine `screen_changed` refusal shows `reply.changed`; every
// other error code explains specifically what happened and what the user can do.
export function askRefusalText(e: ApiError): string {
  let base: string
  switch (e.code) {
    case 'screen_changed':
      base = t('reply.changed')
      break
    case 'prompt_changed':
      base = t('reply.promptChanged')
      break
    case 'instance_changed':
      base = t('reply.instanceChanged')
      break
    case 'state_changed':
      base = t('reply.stateChanged')
      break
    case 'menu_unreadable':
      base = t('error.menu_unreadable')
      break
    case 'menu_changed':
      base = t('reply.menuChanged')
      break
    case 'already_answered':
      base = t('reply.answered')
      break
    case 'not_waiting':
      base = t('reply.notWaiting')
      break
    case 'cannot_verify': {
      const detail = typeof e.extra?.detail === 'string' ? e.extra.detail : ''
      if (detail === 'clipped_unverifiable') base = t('reply.cannotVerifyClipped')
      else if (detail === 'multiple_candidates') base = t('reply.cannotVerifyMultiple')
      else if (detail === 'log_unreadable') base = t('reply.cannotVerifyLogUnreadable')
      else if (detail === 'instance_not_found') base = t('reply.cannotVerifyNoInstance')
      else if (detail === 'own_draft_corrald_outdated') base = t('own.oldCorraldDraftCard')
      else base = t('error.cannot_verify')
      break
    }
    case 'partial_sent': {
      const n = typeof e.extra?.keys_sent === 'number' && e.extra.keys_sent > 0 ? e.extra.keys_sent : 1
      const rawStage = typeof e.extra?.stage === 'string' ? e.extra.stage : ''
      const keyIdx = typeof e.extra?.key_index === 'number' && e.extra.key_index > 0 ? e.extra.key_index : n
      const detail = typeof e.extra?.detail === 'string' ? e.extra.detail : ''
      let stage = t('reply.stage.pre_submit')
      if (rawStage === 'before_enter') stage = t('reply.stage.before_enter')
      else if (rawStage === 'before_key') stage = t('reply.stage.before_key', { n: keyIdx })
      else if (rawStage === 'after_key') stage = t('reply.stage.after_key', { n: keyIdx })
      if (detail === 'check_failed') {
        base = t(n === 1 ? 'reply.partialSentCheckFailedOne' : 'reply.partialSentCheckFailed', { n, stage })
      } else if (detail === 'agent_changed') {
        base = t(n === 1 ? 'reply.partialSentAgentChangedOne' : 'reply.partialSentAgentChanged', { n, stage })
      } else if (detail === 'pane_moved') {
        base = t(n === 1 ? 'reply.partialSentPaneMovedOne' : 'reply.partialSentPaneMoved', { n, stage })
      } else {
        base = t(n === 1 ? 'reply.partialSentOne' : 'reply.partialSent', { n, stage })
      }
      break
    }
    case 'typed_not_sent':
      base = t('reply.typedNotSent')
      break
    case 'check_failed':
      base = t('error.check_failed')
      break
    case 'typed_check_failed':
      base = t(e.extra.stage === 'after_enter' ? 'error.typed_check_failed_after_enter' : 'error.typed_check_failed')
      break
    case 'corrald_unknown_result':
      base = t('corrald.unknownResult')
      break
    case 'herdr_busy':
    case 'busy':
      base = t('herdr.busy')
      break
    default:
      base = errorText(e)
      break
  }
  return appendRefusalRecorded(base, isRefusalRecorded(e))
}

// The steps of an answer, one at a time; a refusal (the screen changed,
// it no longer waits) reads it anew; one whose fate is not known leaves
// the card to the screen.
export function useDrive(
  screen: Screen | null,
  set: (s: Screen) => void,
  reload: () => Promise<void>,
  onDone: () => void,
  callId: string,
  onStart?: () => void,
  opts?: { onNotWaiting?: () => void; onPaneOwnership?: () => void; guard?: AskSubmitGuard; isBusy?: () => boolean },
) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  // (For the call it was not known on: a later one is answered here again.)
  const [unsureOn, setUnsureOn] = useState('')
  const [refusalCode, setRefusalCode] = useState('')
  const unsure = !!unsureOn && unsureOn === callId
  const inFlightRef = useRef(false)
  const startRef = useRef(onStart)
  startRef.current = onStart
  const optsRef = useRef(opts)
  optsRef.current = opts
  const drive: Drive = (run, runOpts) => {
    if (!screen || inFlightRef.current || busy || unsure || optsRef.current?.isBusy?.()) return
    if (!runOpts?.skipCooldown && optsRef.current?.guard && !optsRef.current.guard.canSubmit()) return
    if (!runOpts?.skipCooldown) optsRef.current?.guard?.markSubmit()
    inFlightRef.current = true
    startRef.current?.()
    setBusy(true)
    setError('')
    setRefusalCode('')
    void Promise.resolve()
      .then(() => run(screen))
      .then((s) => (s && readAskScreen(s.text).kind !== 'unknown' ? set(s) : onDone()))
      .catch((e) => {
        optsRef.current?.guard?.reset?.()
        if (isCorraldUnknownResult(e)) {
          setUnsureOn(callId || '?')
          setRefusalCode('corrald_unknown_result')
          setError(t('corrald.unknownResult'))
          void reload()
          return
        }
        if (e instanceof ApiError && (e.code === 'partial_sent' || e.code === 'typed_not_sent' || e.code === 'typed_check_failed')) {
          setUnsureOn(callId || '?')
          setRefusalCode(e.code)
          setError(askRefusalText(e))
          void reload()
          return
        }
        if (e instanceof ApiError && (e.code === 'text_invalid' || e.code === 'text_too_long')) {
          setRefusalCode(e.code)
          setError(errorText(e))
          void reload()
          return
        }
        // (The person's own words: refused before anything was typed, read
        // anew; typed, or Enter perhaps gone, said so and not tried again.)
        if (e instanceof NotAsShown) {
          setRefusalCode('screen_changed')
          setError(t('reply.changed'))
          void reload()
          return
        }
        if (e instanceof Filled || e instanceof MaybeSent) {
          setUnsureOn(callId || '?')
          setRefusalCode('partial_sent')
          setError(t(e instanceof Filled ? 'own.filled' : 'own.maybeSent'))
          void reload()
          return
        }
        if (e instanceof ApiError && e.code === 'not_waiting' && optsRef.current?.onNotWaiting) {
          setRefusalCode('not_waiting')
          optsRef.current.onNotWaiting()
          return
        }
        if (!refused(e)) {
          setUnsureOn(callId || '?')
          setRefusalCode('partial_sent')
          void reload()
        } else {
          if (e instanceof ApiError && (isPaneOwnershipErrorCode(e.code) || e.code === 'agent_changed')) {
            optsRef.current?.onPaneOwnership?.()
          }
          setRefusalCode(e instanceof ApiError ? e.code : '')
          setError(e instanceof ApiError ? askRefusalText(e) : t('error.internal'))
          void reload()
        }
      })
      .finally(() => {
        inFlightRef.current = false
        setBusy(false)
      })
  }
  return { busy, error, refusalCode, unsure, drive, inFlight: () => inFlightRef.current }
}

const at = (s: Screen) => readAskScreen(s.text)
const isScreenChanged = (e: unknown): e is ApiError => e instanceof ApiError && e.status === 409 && e.code === 'screen_changed'
const MAX_REFLOW_RETRIES = 3

// Single source of truth for locating the own-answer row and its terminal draft:
// when a session-log question is bound, ONLY option (log.options.length + 1) can
// be the own row (never misclassifying a real last option as a draft).
export function resolveOwnRow(q: Q, log?: AskLog): { ownN?: number; ownDraft?: string } {
  if (log) {
    const wantOwn = log.call.asks![log.index].options.length + 1
    if (q.own === wantOwn) return { ownN: wantOwn, ownDraft: q.ownDraft }
    const last = q.options[q.options.length - 1]
    if (last && last.n === wantOwn && q.tailDraft !== undefined) return { ownN: wantOwn, ownDraft: q.tailDraft }
    return {}
  }
  return q.own !== undefined ? { ownN: q.own, ownDraft: q.ownDraft } : {}
}

type AnswerState = {
  ownN?: number
  ownTicked?: boolean
  ownRaw?: string
  ticks: Map<number, boolean>
}

function rawRowKey(q: Q, n: number): string | undefined {
  const o = q.options.find((p) => p.n === n)
  if (!o) return undefined
  const rows = o.rows?.length ? o.rows : [o.label, ...(o.desc ? [o.desc] : o.under ? [o.under] : [])]
  return rows.map((r) => r.trim()).filter(Boolean).join('\n')
}

// Wrap-equivalent comparison for two '\n'-joined raw row keys: requires every
// intra-line character to match verbatim and tolerates 0 or 1 space ONLY at
// visual wrap seams so cursor-width reflow never causes false stops while any
// genuine edit or mid-line whitespace change still stops.
function wrapEquivRaw(a: string | undefined, b: string | undefined): boolean {
  if (a === b) return a !== undefined
  if (!a || !b) return false
  const la = a.split('\n').map((s) => s.trim()).filter(Boolean)
  const lb = b.split('\n').map((s) => s.trim()).filter(Boolean)
  if (!la.length || !lb.length) return false
  let ai = 0
  let ak = 0
  let bi = 0
  let bk = 0
  let aSeam = false
  let bSeam = false
  while (ai < la.length && bi < lb.length) {
    if (la[ai][ak] === lb[bi][bk]) {
      ak++
      bk++
      aSeam = false
      bSeam = false
    } else if (aSeam && lb[bi][bk] === ' ') {
      bk++
      aSeam = false
    } else if (bSeam && la[ai][ak] === ' ') {
      ak++
      bSeam = false
    } else {
      return false
    }
    if (ak >= la[ai].length) {
      ai++
      ak = 0
      aSeam = ai < la.length
    }
    if (bk >= lb[bi].length) {
      bi++
      bk = 0
      bSeam = bi < lb.length
    }
  }
  return ai === la.length && bi === lb.length
}

function answerStateOf(q: Q, log?: AskLog): AnswerState {
  const { ownN } = resolveOwnRow(q, log)
  const ticks = new Map<number, boolean>()
  for (const o of q.options) {
    if (o.n !== ownN) ticks.set(o.n, !!o.ticked)
  }
  const ownOpt = ownN !== undefined ? q.options.find((o) => o.n === ownN) : undefined
  return {
    ownN,
    ownTicked: ownOpt ? !!ownOpt.ticked : undefined,
    ownRaw: ownOpt && ownN !== undefined ? rawRowKey(q, ownN) : undefined,
    ticks,
  }
}

function sameAnswerState(x: Q, expected: AnswerState): boolean {
  if (expected.ownN !== undefined) {
    const ownOpt = x.options.find((o) => o.n === expected.ownN)
    if (ownOpt) {
      if (expected.ownTicked !== undefined && !!ownOpt.ticked !== expected.ownTicked) return false
      if (expected.ownRaw !== undefined && !wrapEquivRaw(rawRowKey(x, expected.ownN), expected.ownRaw)) return false
    } else if (!x.partial && expected.ownRaw !== undefined) {
      return false
    }
  }
  for (const o of x.options) {
    if (o.n === expected.ownN) continue
    if (expected.ticks.has(o.n) && !!o.ticked !== expected.ticks.get(o.n)) return false
  }
  return true
}

// Moves to choice n (by ↑↓, at most four keys a time), then Enter — or presses
// digit n directly when directDigit is true and the full lone prompt is shown.
// Snapshots any own-answer row and its raw content at click time (for BOTH
// ordinary options and direct own-row submit) so terminal draft changes during
// navigation, 409 reflow retries, or before Enter stop immediately with
// NotAsShown and never press Enter on an unconfirmed draft/note.
export async function pickWithEnter(
  target: ReplyTarget,
  now: Screen,
  q0: Q,
  n: number,
  log?: AskLog,
  directDigit = false,
  expectedOwnRaw?: string,
): Promise<Screen> {
  const pin = now.instance_id
  const sameInst = (x: Screen) => !pin || x.instance_id === pin
  const baseOwnN = expectedOwnRaw !== undefined ? n : resolveOwnRow(q0, log).ownN
  const baseOwnRaw = expectedOwnRaw !== undefined ? expectedOwnRaw : baseOwnN !== undefined ? rawRowKey(q0, baseOwnN) : undefined
  const draftOK = (x: Q) => {
    if (baseOwnN === undefined || baseOwnRaw === undefined) return true
    const curRaw = rawRowKey(x, baseOwnN)
    if (curRaw === undefined) return !!x.partial
    return wrapEquivRaw(curRaw, baseOwnRaw)
  }
  let s = now
  let reflows = 0
  let moves = 0
  let sentKeys = 0
  const afterNav = (e: unknown, stage: 'before_enter' | 'before_key') => {
    if (sentKeys > 0 && !isCorraldUnknownResult(e) && e instanceof ApiError && refused(e)) {
      const detail = e.code === 'check_failed' || e.code === 'agent_changed' || e.code === 'pane_moved' ? e.code : ''
      return new ApiError(409, 'partial_sent', e.message, { ...e.extra, keys_sent: sentKeys, stage, ...(detail ? { detail } : {}) })
    }
    return e
  }
  const rereadOnReflow = async (e: unknown): Promise<boolean> => {
    if (!isScreenChanged(e) || reflows >= MAX_REFLOW_RETRIES) return false
    reflows++
    await sleep(150)
    let fresh: Screen
    try {
      fresh = await target.screen()
    } catch {
      throw new Unsure()
    }
    const fq = at(fresh)
    if (!sameInst(fresh) || !sameQ(fq, q0, log) || !draftOK(fq)) return false
    s = fresh
    return true
  }
  for (;;) {
    const q = at(s)
    if (!sameInst(s) || !sameQ(q, q0, log) || !draftOK(q)) throw new NotAsShown()
    const lastN = q.options[q.options.length - 1]?.n ?? q.options.length
    const submitRow = lastN + 1
    const chatRow = q.submit ? lastN + 2 : lastN + 1
    const cur = q.options.find((o) => o.cursor)?.n ?? (q.submit?.cursor ? submitRow : q.chat?.cursor ? chatRow : undefined)
    const { ownN } = resolveOwnRow(q, log)
    if (moves === 0 && directDigit && !q.partial && q.tabs.length === 0 && !q.beside && cur !== ownN && !q.chat?.cursor && !q.submit?.cursor && expectedOwnRaw === undefined) {
      const choice = q.options.find((o) => o.n === n)?.label
      try {
        return await step(target, s, [String(n)], (x) => !sameQ(x, q0, log), pin, choice)
      } catch (e) {
        if (await rereadOnReflow(e)) continue
        throw e
      }
    }
    if (cur === undefined) throw new Unsure()
    if (cur === n) {
      try {
        return await step(target, s, ['enter'], (x) => !sameQ(x, q0, log), pin)
      } catch (e) {
        if (await rereadOnReflow(e)) continue
        throw afterNav(e, 'before_enter')
      }
    }
    if (moves >= 4) throw new Unsure()
    const d = n - cur
    const keys = Array(Math.min(4, Math.abs(d))).fill(d > 0 ? 'down' : 'up')
    const want = cur + (d > 0 ? keys.length : -keys.length)
    try {
      s = await step(
        target,
        s,
        keys,
        (x, raw) => sameInst(raw) && sameQ(x, q0, log) && draftOK(x) && x.options.find((o) => o.cursor)?.n === want,
        pin,
        undefined,
        (raw) => {
          if (!sameInst(raw)) return true
          const rx = at(raw)
          return !sameQ(rx, q0, log) || !draftOK(rx)
        },
      )
      sentKeys += keys.length
      moves++
    } catch (e) {
      if (await rereadOnReflow(e)) continue
      throw afterNav(e, 'before_key')
    }
  }
}

// Toggles a single multi-select option n on the terminal (scrolling into view
// first when partial) and waits until the terminal screen reflects the flipped
// tick while all other choices remain unchanged.
export async function toggleTick(target: ReplyTarget, now: Screen, q0: Q, n: number, log?: AskLog): Promise<Screen> {
  const pin = now.instance_id
  const sameInst = (x: Screen) => !pin || x.instance_id === pin
  const baseState = answerStateOf(q0, log)
  let s = now
  let reflows = 0
  let moves = 0
  let sentKeys = 0
  const afterNav = (e: unknown) => {
    if (sentKeys > 0 && !isCorraldUnknownResult(e) && e instanceof ApiError && refused(e)) {
      const detail = e.code === 'check_failed' || e.code === 'agent_changed' || e.code === 'pane_moved' ? e.code : ''
      return new ApiError(409, 'partial_sent', e.message, { ...e.extra, keys_sent: sentKeys, stage: 'before_key', ...(detail ? { detail } : {}) })
    }
    return e
  }
  const initOpt = q0.options.find((p) => p.n === n)
  let wantTicked: boolean | undefined = initOpt ? !initOpt.ticked : undefined
  const rereadOnReflow = async (e: unknown): Promise<boolean> => {
    if (!isScreenChanged(e) || reflows >= MAX_REFLOW_RETRIES) return false
    reflows++
    await sleep(150)
    let fresh: Screen
    try {
      fresh = await target.screen()
    } catch {
      throw new Unsure()
    }
    const fq = at(fresh)
    if (!sameInst(fresh) || !sameQ(fq, q0, log) || !sameAnswerState(fq, baseState)) return false
    s = fresh
    return true
  }
  for (;;) {
    const q = at(s)
    if (!sameInst(s) || !sameQ(q, q0, log) || !sameAnswerState(q, baseState)) throw new NotAsShown()
    const lastN = q.options[q.options.length - 1]?.n
    const submitRow = lastN !== undefined ? lastN + 1 : q.options.length + 1
    const chatRow = q.submit ? submitRow + 1 : submitRow
    const curRow = q.options.find((o) => o.cursor)?.n ?? (q.submit?.cursor ? submitRow : q.chat?.cursor ? chatRow : undefined)
    const was = q.options.find((p) => p.n === n)
    if (!was) {
      if (!log || moves >= 4) throw new Unsure()
      if (curRow === undefined || curRow === n) throw new Unsure()
      const d = n - curRow
      const keys = Array(Math.min(4, Math.abs(d))).fill(d > 0 ? 'down' : 'up')
      const targetN = curRow + (d > 0 ? keys.length : -keys.length)
      try {
        s = await step(
          target,
          s,
          keys,
          (x, raw) => sameInst(raw) && sameQ(x, q0, log) && sameAnswerState(x, baseState) && x.options.find((o) => o.cursor)?.n === targetN,
          pin,
          undefined,
          (raw) => {
            if (!sameInst(raw)) return true
            const rx = at(raw)
            return !sameQ(rx, q0, log) || !sameAnswerState(rx, baseState)
          },
        )
        sentKeys += keys.length
        moves++
      } catch (e) {
        if (await rereadOnReflow(e)) continue
        throw afterNav(e)
      }
      continue
    }
    if (wantTicked === undefined) wantTicked = !was.ticked
    if (!!was.ticked === wantTicked) return s
    // When cursor sits on the free-text "Type something else" (or draft) row or
    // on the multi-select "Next"/"Submit" row, move the cursor onto option n
    // first so sending a digit never types into the text input.
    const cur = q.options.find((o) => o.cursor)?.n
    const { ownN } = resolveOwnRow(q, log)
    if ((ownN !== undefined && cur === ownN) || q.submit?.cursor || q.chat?.cursor) {
      if (moves >= 4) throw new Unsure()
      const fromRow = q.chat?.cursor ? chatRow : q.submit?.cursor ? submitRow : cur!
      const d = n - fromRow
      if (d === 0) throw new Unsure()
      const keys = Array(Math.min(4, Math.abs(d))).fill(d > 0 ? 'down' : 'up')
      const targetN = fromRow + (d > 0 ? keys.length : -keys.length)
      try {
        s = await step(
          target,
          s,
          keys,
          (x, raw) => sameInst(raw) && sameQ(x, q0, log) && sameAnswerState(x, baseState) && x.options.find((o) => o.cursor)?.n === targetN,
          pin,
          undefined,
          (raw) => {
            if (!sameInst(raw)) return true
            const rx = at(raw)
            return !sameQ(rx, q0, log) || !sameAnswerState(rx, baseState)
          },
        )
        sentKeys += keys.length
        moves++
      } catch (e) {
        if (await rereadOnReflow(e)) continue
        throw afterNav(e)
      }
      continue
    }
    // (That tick turned, the others and any own-row draft as they were.)
    const prevOpts = q.options
    const nextTicks = new Map(baseState.ticks)
    nextTicks.set(n, !!wantTicked)
    const afterToggleState: AnswerState = { ...baseState, ticks: nextTicks }
    try {
      return await step(
        target,
        s,
        [String(n)],
        (x, raw) =>
          sameInst(raw) &&
          sameQ(x, q0, log) &&
          sameAnswerState(x, afterToggleState) &&
          (q.partial || x.partial
            ? x.options.find((p) => p.n === n)?.ticked === wantTicked
            : x.options.every((p, i) => p.n === ownN || !!p.ticked === (p.n === n ? wantTicked : !!prevOpts[i]?.ticked))),
        pin,
        was.label,
        (raw) => !sameInst(raw),
      )
    } catch (e) {
      if (await rereadOnReflow(e)) continue
      throw afterNav(e)
    }
  }
}

// Navigates to the Submit row of a multi-select question and presses Enter.
// Verifies instance_id, question identity, all visible ticks, and any own-row
// draft remain identical to the user's clicked snapshot before every step and
// right before pressing Enter.
export async function submitMulti(target: ReplyTarget, now: Screen, q0: Q, log?: AskLog): Promise<Screen> {
  const pin = now.instance_id
  const sameInst = (x: Screen) => !pin || x.instance_id === pin
  const baseState = answerStateOf(q0, log)
  let s = now
  let reflows = 0
  const rereadOnReflow = async (e: unknown): Promise<boolean> => {
    if (!isScreenChanged(e) || reflows >= MAX_REFLOW_RETRIES) return false
    reflows++
    await sleep(150)
    let fresh: Screen
    try {
      fresh = await target.screen()
    } catch {
      throw new Unsure()
    }
    const fq = at(fresh)
    if (!sameInst(fresh) || !sameQ(fq, q0, log) || !sameAnswerState(fq, baseState)) return false
    s = fresh
    return true
  }
  const total = log ? log.call.asks![log.index].options.length : 0
  // (Submit: the line after the last choice; the cursor on it already, or on a choice.)
  let subMoves = 0
  let sentKeys = 0
  const afterNav = (e: unknown, stage: 'before_enter' | 'before_key') => {
    if (sentKeys > 0 && !isCorraldUnknownResult(e) && e instanceof ApiError && refused(e)) {
      const detail = e.code === 'check_failed' || e.code === 'agent_changed' || e.code === 'pane_moved' ? e.code : ''
      return new ApiError(409, 'partial_sent', e.message, { ...e.extra, keys_sent: sentKeys, stage, ...(detail ? { detail } : {}) })
    }
    return e
  }
  for (;;) {
    const q = at(s)
    if (!sameInst(s) || !sameQ(q, q0, log) || !sameAnswerState(q, baseState)) throw new NotAsShown()
    if (q.submit?.cursor) {
      try {
        return await step(target, s, ['enter'], (x) => !sameQ(x, q0, log), pin)
      } catch (e) {
        if (await rereadOnReflow(e)) continue
        throw afterNav(e, 'before_enter')
      }
    }
    if (subMoves >= 4) throw new Unsure()
    if (q.chat?.cursor) {
      try {
        s = await step(
          target,
          s,
          ['up'],
          (x, raw) => sameInst(raw) && sameQ(x, q0, log) && sameAnswerState(x, baseState) && !!x.submit?.cursor,
          pin,
          undefined,
          (raw) => {
            if (!sameInst(raw)) return true
            const rx = at(raw)
            return !sameQ(rx, q0, log) || !sameAnswerState(rx, baseState)
          },
        )
        sentKeys += 1
        subMoves++
        continue
      } catch (e) {
        if (await rereadOnReflow(e)) continue
        throw afterNav(e, 'before_key')
      }
    }
    const cur = q.options.find((o) => o.cursor)?.n
    if (cur === undefined) throw new Unsure()
    const lastN = q.options[q.options.length - 1]?.n ?? q.options.length
    const totalRows = q.partial && total > 0 ? total + 1 : Math.max(q.options.length, lastN)
    const left = totalRows - cur + 1
    if (left <= 0) throw new Unsure()
    const stepN = Math.min(4, left)
    const last = stepN === left
    try {
      s = await step(
        target,
        s,
        Array(stepN).fill('down'),
        (x, raw) => sameInst(raw) && sameQ(x, q0, log) && sameAnswerState(x, baseState) && (last ? !!x.submit?.cursor : x.options.find((o) => o.cursor)?.n !== cur || !!x.submit?.cursor),
        pin,
        undefined,
        (raw) => {
          if (!sameInst(raw)) return true
          const rx = at(raw)
          return !sameQ(rx, q0, log) || !sameAnswerState(rx, baseState)
        },
      )
      sentKeys += stepN
      subMoves++
    } catch (e) {
      if (await rereadOnReflow(e)) continue
      throw afterNav(e, 'before_key')
    }
  }
}

// lead: what it said before asking, where only its screen shows it (see screenCall).
export function AskPanel({
  call,
  index,
  shown,
  target,
  drive,
  busy,
  alive,
  lead,
  onTyped,
  onAct,
  ownDraftCorraldOutdated,
  ownDraftCorraldSemOutdated,
}: {
  call: ConvoTool
  index: number
  shown: Q
  target: ReplyTarget
  drive: Drive
  busy: boolean
  alive: () => boolean
  lead?: string[]
  onTyped?: () => void
  onAct?: () => void
  ownDraftCorraldOutdated?: boolean
  ownDraftCorraldSemOutdated?: boolean
}) {
  const ask = call.asks![index]
  // (Ticked state always comes directly from what the terminal screen reports so
  // the card never displays an unsent or stale selection.)
  const ticked = new Set(shown.options.filter((o) => o.ticked).map((o) => o.n))
  const [preview, setPreview] = useState(-1)
  const logRef = call.id?.startsWith('screen:') ? undefined : { call, index }
  const { ownN, ownDraft } = resolveOwnRow(shown, logRef)
  const ownKeep = call.id ? `${target.key} ${call.id} ${index} own` : undefined
  const [multiOwnText, setMultiOwnText] = useState(() => (ownKeep && cardDrafts.get(ownKeep)) || ownDraft || '')
  const prevMultiOwnKeep = useRef(ownKeep)
  const prevMultiOwnDraft = useRef(ownDraft)
  useEffect(() => {
    if (prevMultiOwnKeep.current !== ownKeep) {
      prevMultiOwnKeep.current = ownKeep
      prevMultiOwnDraft.current = ownDraft
      setMultiOwnText((ownKeep && cardDrafts.get(ownKeep)) || ownDraft || '')
      return
    }
    if (prevMultiOwnDraft.current !== ownDraft) {
      const prevTerm = normalizeInlineText(prevMultiOwnDraft.current ?? '').trim()
      prevMultiOwnDraft.current = ownDraft
      const cached = ownKeep ? cardDrafts.get(ownKeep) : undefined
      const curCard = normalizeInlineText(multiOwnText).trim()
      if (!cached && curCard === prevTerm) {
        setMultiOwnText(ownDraft || '')
      }
    }
  }, [ownKeep, ownDraft])
  const draftCardBlocked = !!ownDraft && !!ownDraftCorraldSemOutdated
  const draftEditBlocked = !!ownDraft && (!!ownDraftCorraldOutdated || !!ownDraftCorraldSemOutdated)
  const multiOwnClean = normalizeInlineText(multiOwnText)
  const multiOwnInvalid =
    ask.multi && !draftEditBlocked && ownN !== undefined && !shown.partial && !!target.fill && !!multiOwnClean.trim() && !ownOK(multiOwnClean)
  // Submit a multi-select question while keeping the terminal's own-row draft
  // (and its [✔] tick) and all other checkboxes consistent with the card.
  // Both "Continue" and "Use this" derive edit state from comparing the shared
  // card input text against the live terminal draft (including after restoring
  // cached edits from cardDrafts across agent switches).
  const submitMultiWithOwn = async (now: Screen, desiredOwn?: string): Promise<Screen> => {
    let s = now
    const qInitial = at(now)
    if (!sameQ(qInitial, shown, logRef) || !sameAnswerState(qInitial, answerStateOf(shown, logRef))) throw new NotAsShown()
    let edited = false
    if (ask.multi && !draftEditBlocked && ownN !== undefined && !shown.partial && target.fill && (ownDraft !== undefined || desiredOwn !== undefined)) {
      const rawNext = desiredOwn !== undefined ? desiredOwn : multiOwnText
      const cleanNext = normalizeInlineText(rawNext)
      const nextOwn = cleanNext.trim()
      if (nextOwn && !ownOK(cleanNext)) {
        throw new ApiError(400, 'text_too_long', t('own.tooLong'))
      }
      const curOwn = normalizeInlineText(ownDraft ?? '').trim()
      edited = nextOwn !== curOwn
      if (edited) {
        s = await ownWords(target, s, questionOwn(ownN, { multi: true, submit: false }), nextOwn, alive)
      }
    }
    const qNow = at(s)
    try {
      return await submitMulti(withAlive(target, alive), s, edited && qNow.kind === 'question' ? qNow : shown, logRef)
    } catch (e) {
      // Once ownWords already changed the terminal draft in this operation, a
      // later pre-send refusal (such as 409 check_failed) must not claim that
      // nothing was sent.
      if (edited && !isCorraldUnknownResult(e) && refused(e)) {
        throw new Filled()
      }
      throw e
    }
  }
  // (A lone question shown whole with nothing beside: a digit answers it at once.
  // Scrolled/partial prompts navigate with ↑/↓ and Enter so off-screen choices
  // scroll into view and are verified on screen before confirming.)
  const pick = (n: number) => {
    if (busy || draftCardBlocked) return
    drive((now) => {
      if (!sameQ(at(now), shown, logRef)) throw new Unsure()
      const direct = !shown.partial && call.asks!.length === 1 && shown.tabs.length === 0 && !shown.beside && !shown.chat?.cursor && !shown.submit?.cursor
      return pickWithEnter(withAlive(target, alive), now, shown, n, logRef, direct)
    })
  }
  return (
    <div className="convo-ask-structured">
      {!!lead?.length && <div className="convo-ask-lead">{lead.join('\n')}</div>}
      {shown.tabs.length > 1 && call.asks!.length !== shown.tabs.length && (
        <p className="convo-ask-of">{t('ask.oneOfTabs', { n: shown.tabs.length, done: shown.tabs.filter((x) => x.answered).length })}</p>
      )}
      {shown.tabs.length > 1 && call.asks!.length === shown.tabs.length && (
        <ol className="convo-ask-tabs" aria-label={t('ask.questions')}>
          {call.asks!.map((a, i) => {
            const done = Boolean(shown.tabs[i]?.answered)
            return (
              <li key={i} className={(i === index ? 'is-now ' : '') + (done ? 'is-done' : 'is-todo')} aria-current={i === index || undefined}>
                {a.header || t('ask.nth', { n: i + 1 })}
                <span className="sr-only">{' · ' + t(done ? 'ask.answered' : 'ask.unanswered')}</span>
              </li>
            )
          })}
        </ol>
      )}
      <div className="convo-ask-q">{ask.question}</div>
      {ask.multi && <p className="convo-ask-hint">{t('ask.many')}</p>}
      <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
        {ask.options.map((o, i) => {
          const n = i + 1
          return (
            <div key={n} className="convo-ask-opt-wrap">
              <button
                type="button"
                className={'convo-ask-opt' + (ask.multi && ticked.has(n) ? ' is-ticked' : '')}
                disabled={busy || draftCardBlocked}
                aria-pressed={ask.multi ? ticked.has(n) : undefined}
                onClick={() => {
                  if (busy || draftCardBlocked) return
                  if (!ask.multi) return pick(n)
                  onAct?.()
                  drive((now) => toggleTick(withAlive(target, alive), now, shown, n, logRef), { skipCooldown: true })
                }}
              >
                {/* (A number is a key to press: not shown on a touch screen, see CSS. A tick is what is chosen.) */}
                <span className={'convo-ask-key' + (ask.multi ? '' : ' is-num')} aria-hidden={ask.multi ? undefined : true}>{ask.multi ? (ticked.has(n) ? '✓' : '') : n}</span>
                <span className="convo-ask-what">
                  <span className="convo-ask-label">{o.label}</span>
                  {o.description && <span className="convo-ask-desc">{o.description}</span>}
                </span>
              </button>
              {o.preview && (
                <button type="button" className="link-btn convo-ask-preview-btn" aria-expanded={preview === n} onClick={() => setPreview(preview === n ? -1 : n)}>
                  {t(preview === n ? 'ask.hidePreview' : 'ask.preview')}
                </button>
              )}
              {o.preview && preview === n && <pre className="convo-pre convo-ask-preview">{o.preview}</pre>}
            </div>
          )
        })}
      </div>
      {ask.multi && ownDraft && !shown.partial && ownN !== undefined && target.fill &&
        (draftEditBlocked ? (
          <div className="convo-ask-text convo-ask-own">
            <input className="input" value={ownDraft} readOnly aria-label={t('own.answer')} />
            <p className="convo-ask-hint">
              {t(draftCardBlocked ? 'own.oldCorraldDraftCard' : 'own.oldCorraldDraft')}
              <ToTerminal />
            </p>
          </div>
        ) : (
          <OwnBox
            label={t('own.answer')}
            goLabel={t('own.useThis')}
            defaultValue={ownDraft}
            preserveDirtyOnClear
            hint={t('own.terminalDraftHint')}
            keep={ownKeep}
            busy={busy}
            onTyped={onTyped}
            onChange={(v) => {
              setMultiOwnText(v)
            }}
            onGo={(text) => drive((now) => submitMultiWithOwn(now, text), { skipCooldown: true })}
          />
        ))}
      {ask.multi && (
        <button
          type="button"
          className="btn btn-primary convo-ask-go"
          disabled={busy || multiOwnInvalid || draftCardBlocked}
          onClick={() => {
            if (busy || multiOwnInvalid || draftCardBlocked) return
            drive((now) => submitMultiWithOwn(now), { skipCooldown: true })
          }}
        >
          {t('ask.goOn')}
        </button>
      )}
      {(ownN !== undefined || shown.partial) &&
        (!ask.multi && !shown.partial && ownN !== undefined && target.fill ? (
          draftEditBlocked ? (
            <div className="convo-ask-text convo-ask-own">
              <input className="input" value={ownDraft} readOnly aria-label={t('own.answer')} />
              <p className="convo-ask-hint">
                {t(
                  draftCardBlocked
                    ? shown.newLayout
                      ? 'own.oldCorraldDraftCardNote'
                      : 'own.oldCorraldDraftCard'
                    : shown.newLayout
                      ? 'own.oldCorraldDraftNote'
                      : 'own.oldCorraldDraft',
                )}
                <ToTerminal />
              </p>
            </div>
          ) : (
            <OwnBox
              label={t('own.answer')}
              goLabel={t('own.useThis')}
              defaultValue={ownDraft}
              preserveDirtyOnClear
              hint={ownDraft ? t(shown.newLayout ? 'own.terminalDraftNoteHint' : 'own.terminalDraftHint') : undefined}
              keep={ownKeep}
              busy={busy}
              onTyped={onTyped}
              onGo={(text) =>
                drive((now) => {
                  if (ownDraft !== undefined && normalizeInlineText(text).trim() === normalizeInlineText(ownDraft).trim()) {
                    return pickWithEnter(withAlive(target, alive), now, shown, ownN, logRef, false, rawRowKey(shown, ownN))
                  }
                  return ownWords(target, now, questionOwn(ownN), text, alive)
                })
              }
            />
          )
        ) : ask.multi && ownDraft && !shown.partial && ownN !== undefined && target.fill ? null : (
          <p className="convo-ask-hint">
            {draftCardBlocked
              ? t(!ask.multi && shown.newLayout ? 'own.oldCorraldDraftCardNote' : 'own.oldCorraldDraftCard')
              : ownDraft
                ? t(!ask.multi && shown.newLayout ? 'ask.ownDraftInTerminalNote' : 'ask.ownDraftInTerminal', { draft: ownDraft })
                : t('ask.ownInTerminal')}
            <ToTerminal />
          </p>
        ))}
    </div>
  )
}

// What was written into a question's card and not sent yet, by the card's
// key (its process and its question): kept while the person goes to another
// agent and back, for the page's life — never stored, the words are theirs
// and the question passes. (Bounded: the oldest go.)
export const cardDrafts = new Map<string, string>()
export const cardTicks = new Map<string, number[]>()
registerDraftCheck(() => {
  for (const v of cardDrafts.values()) if (v.trim()) return true
  return false
})
export function keepDraft<T>(m: Map<string, T>, key: string | undefined, v: T | undefined) {
  if (!key) return
  m.delete(key)
  if (v === undefined || (typeof v === 'string' && !v)) return
  m.set(key, typeof v === 'string' && v.length > 4000 ? (v.slice(0, 4000) as T) : v)
  while (m.size > 50) m.delete(m.keys().next().value!)
}

// Where this card cannot take the person's own words: the way to the
// terminal that can, in the line that says so.
function ToTerminal() {
  const go = useContext(ShowTerminal)
  return go ? (
    <button type="button" className="link-btn convo-ask-there" onClick={go}>
      {t('convo.toTerminal')}
    </button>
  ) : null
}

// A line of the person's own, into a row of the prompt that takes it.
// keep: where what is typed is kept while it is not sent (see cardDrafts).
export function OwnBox({
  label,
  busy,
  onGo,
  onTyped,
  onChange,
  hint,
  keep,
  goLabel,
  defaultValue,
  preserveDirtyOnClear,
}: {
  label: string
  busy: boolean
  onGo: (text: string) => void
  onTyped?: () => void
  onChange?: (text: string) => void
  hint?: string
  keep?: string
  goLabel?: string
  defaultValue?: string
  preserveDirtyOnClear?: boolean
}) {
  const [text, setTextNow] = useState(() => (keep && cardDrafts.get(keep)) || defaultValue || '')
  const dirty = useRef(
    Boolean(keep && cardDrafts.get(keep) && normalizeInlineText(cardDrafts.get(keep)!).trim() !== normalizeInlineText(defaultValue ?? '').trim()),
  )
  const setText = (v: string) => {
    dirty.current = true
    setTextNow(v)
    keepDraft(cardDrafts, keep, v)
  }
  // (Another question in the same place: its own words, or none — not the last one's.)
  const was = useRef(keep)
  useEffect(() => {
    if (was.current === keep) return
    was.current = keep
    const cached = keep ? cardDrafts.get(keep) : undefined
    dirty.current = Boolean(cached && normalizeInlineText(cached).trim() !== normalizeInlineText(defaultValue ?? '').trim())
    setTextNow(cached || defaultValue || '')
  }, [keep])
  // Sync with parent defaultValue changes. External terminal refreshes
  // (preserveDirtyOnClear) never wipe edits the user already typed in the card,
  // while preset-option clicks (default) still clear the box.
  const prevDefault = useRef(defaultValue)
  useEffect(() => {
    if (prevDefault.current && !defaultValue) {
      if (!preserveDirtyOnClear || !dirty.current) {
        dirty.current = false
        setTextNow('')
        keepDraft(cardDrafts, keep, '')
      }
    } else if (defaultValue && prevDefault.current !== defaultValue && !dirty.current && !(keep && cardDrafts.get(keep))) {
      setTextNow(defaultValue)
    }
    prevDefault.current = defaultValue
  }, [defaultValue])
  const clean = normalizeInlineText(text)
  const ok = ownOK(clean)
  const long = [...clean].length > 1000
  return (
    <form
      className="convo-ask-text convo-ask-own"
      onSubmit={(e) => {
        e.preventDefault()
        // (Kept after it goes: refused or lost, it is still there; the card goes once answered, and its key with its question.)
        if (ok && !busy) onGo(clean)
      }}
    >
      <input
        className="input"
        value={text}
        disabled={busy}
        placeholder={label}
        aria-label={label}
        autoCapitalize="none"
        autoCorrect="off"
        onChange={(e) => {
          const v = normalizeInlineText(e.target.value)
          setText(v)
          onChange?.(v)
          if (v.trim()) onTyped?.()
        }}
      />
      <button className="btn" disabled={busy || !ok}>
        {goLabel ?? t('own.go')}
      </button>
      {long && <p className="convo-ask-hint is-warn">{t('own.tooLong')}</p>}
      {hint && <p className="convo-ask-hint">{hint}</p>}
    </form>
  )
}

// Single-input permission-amend control for Claude Code approvals ("Tab to amend"):
// one note field paired with explicit Deny/Allow buttons so the user never has
// to choose among three stacked redundant text boxes.
export function AmendBox({
  busy,
  onNo,
  onYes,
  onTyped,
  keep,
}: {
  busy: boolean
  onNo?: (text: string) => void
  onYes?: (text: string) => void
  onTyped?: () => void
  keep?: string
}) {
  const [text, setTextNow] = useState(() => (keep && cardDrafts.get(keep)) || '')
  const setText = (v: string) => (setTextNow(v), keepDraft(cardDrafts, keep, v))
  const was = useRef(keep)
  useEffect(() => {
    if (was.current === keep) return
    was.current = keep
    setTextNow((keep && cardDrafts.get(keep)) || '')
  }, [keep])
  const clean = normalizeInlineText(text)
  const ok = ownOK(clean)
  const long = [...clean].length > 1000
  const primary = onNo ?? onYes
  return (
    <form
      className="convo-ask-text convo-ask-own convo-ask-amend"
      onSubmit={(e) => {
        e.preventDefault()
        if (ok && !busy && primary) primary(clean)
      }}
    >
      <input
        className="input"
        value={text}
        disabled={busy}
        placeholder={t('own.amendPlaceholder')}
        aria-label={t('own.amendPlaceholder')}
        autoCapitalize="none"
        autoCorrect="off"
        onChange={(e) => {
          const v = normalizeInlineText(e.target.value)
          setText(v)
          if (v.trim()) onTyped?.()
        }}
      />
      <div className="convo-ask-amend-acts">
        {onNo && (
          <button type="submit" className="btn" disabled={busy || !ok}>
            {t('own.amendNo')}
          </button>
        )}
        {onYes && (
          <button
            type={onNo ? 'button' : 'submit'}
            className="btn"
            disabled={busy || !ok}
            onClick={onNo ? () => ok && !busy && onYes(clean) : undefined}
          >
            {t('own.amendYes')}
          </button>
        )}
      </div>
      {long && <p className="convo-ask-hint is-warn">{t('own.tooLong')}</p>}
    </form>
  )
}

type R = Extract<AskScreen, { kind: 'review' }>

// The screen still shows the exact same review page (answers, completeness, and options).
const sameReview = (x: AskScreen, r0: R): x is R =>
  x.kind === 'review' &&
  x.incomplete === r0.incomplete &&
  x.answers.length === r0.answers.length &&
  x.answers.every((a, i) => sameWords(a.question, r0.answers[i].question) && sameWords(a.answer, r0.answers[i].answer)) &&
  x.options.length === r0.options.length &&
  x.options.every((o, i) => o.n === r0.options[i].n && sameWords(o.label, r0.options[i].label))

// Moves to choice n on the review page (by ↑↓), then Enter — works even when
// digit shortcuts do not auto-submit on tabbed AskUserQuestion dialogs.
// Re-verifies that answers and option labels stay unchanged before every step.
export async function pickReview(target: ReplyTarget, now: Screen, n: number, expected?: R): Promise<Screen> {
  const pin = now.instance_id
  const sameInst = (x: Screen) => !pin || x.instance_id === pin
  const initial = at(now)
  const r0 = expected ?? (initial.kind === 'review' ? initial : null)
  if (!r0 || !sameReview(initial, r0)) throw new Unsure()
  let s = now
  let reflows = 0
  let moves = 0
  let sentKeys = 0
  const afterNav = (e: unknown, stage: 'before_enter' | 'before_key') => {
    if (sentKeys > 0 && !isCorraldUnknownResult(e) && e instanceof ApiError && refused(e)) {
      const detail = e.code === 'check_failed' || e.code === 'agent_changed' || e.code === 'pane_moved' ? e.code : ''
      return new ApiError(409, 'partial_sent', e.message, { ...e.extra, keys_sent: sentKeys, stage, ...(detail ? { detail } : {}) })
    }
    return e
  }
  const rereadOnReflow = async (e: unknown): Promise<boolean> => {
    if (!isScreenChanged(e) || reflows >= MAX_REFLOW_RETRIES) return false
    reflows++
    await sleep(150)
    let fresh: Screen
    try {
      fresh = await target.screen()
    } catch {
      throw new Unsure()
    }
    if (!sameInst(fresh) || !sameReview(at(fresh), r0)) return false
    s = fresh
    return true
  }
  for (;;) {
    const r = at(s)
    if (!sameInst(s) || !sameReview(r, r0)) throw new NotAsShown()
    const cur = r.options.find((o) => o.cursor)?.n
    if (cur === undefined) throw new Unsure()
    if (cur === n) {
      try {
        return await step(target, s, ['enter'], (x) => !sameReview(x, r0), pin)
      } catch (e) {
        if (await rereadOnReflow(e)) continue
        throw afterNav(e, 'before_enter')
      }
    }
    if (moves >= 4) throw new Unsure()
    const d = n - cur
    const keys = Array(Math.min(4, Math.abs(d))).fill(d > 0 ? 'down' : 'up')
    const want = cur + (d > 0 ? keys.length : -keys.length)
    try {
      s = await step(
        target,
        s,
        keys,
        (x, raw) => sameInst(raw) && sameReview(x, r0) && x.options.find((o) => o.cursor)?.n === want,
        pin,
        undefined,
        (raw) => !sameInst(raw) || !sameReview(at(raw), r0),
      )
      sentKeys += keys.length
      moves++
    } catch (e) {
      if (await rereadOnReflow(e)) continue
      throw afterNav(e, 'before_key')
    }
  }
}

// The page that reviews the answers before they go: as the screen says it.
export function ReviewPanel({ shown, digest, target, drive, busy, alive, onAct }: { shown: Extract<AskScreen, { kind: 'review' }>; digest: string; target: ReplyTarget; drive: Drive; busy: boolean; alive: () => boolean; onAct?: () => void }) {
  return (
    <div className="convo-ask-structured">
      <div className="convo-ask-q">{t('ask.review')}</div>
      {shown.incomplete && <p className="convo-ask-hint is-warn">{t('ask.incomplete')}</p>}
      {shown.answers.length > 0 && (
        <dl className={'convo-ask-answers' + (shown.compact ? ' is-compact' : '')}>
          {shown.answers.map((a, i) => {
            const unanswered = /^Not answered$/i.test(a.answer.trim())
            return (
              <div key={i}>
                <dt>{shown.compact ? t('ask.reviewHeader', { header: a.question }) : a.question}</dt>
                <dd className={unanswered ? 'is-unanswered' : undefined}>{unanswered ? t('ask.reviewNotAnswered') : a.answer}</dd>
              </div>
            )
          })}
        </dl>
      )}
      <Choices digest={digest} options={shown.options} busy={busy} onAct={onAct} onPick={(n) => drive((now) => pickReview(withAlive(target, alive), now, n, shown))} />
    </div>
  )
}

// A plan put to the person: the plan as the log has it, the choices as the
// screen shows them (one that lasts beyond this: a second tap).
export function PlanPanel({ call, shown, digest, target, drive, busy, onScreen, alive, onTyped, onAct }: { call: ConvoTool; shown: Extract<AskScreen, { kind: 'plan' }>; digest: string; target: ReplyTarget; drive: Drive; busy: boolean; onScreen: () => void; alive: () => boolean; onTyped?: () => void; onAct?: () => void }) {
  return (
    <div className="convo-ask-structured">
      <div className="convo-ask-q">{t(target.agent === 'codex' ? 'ask.planCodex' : 'ask.plan')}</div>
      {call.plan ? (
        <div className="convo-ask-plan convo-md">
          <Markdown text={call.plan} />
        </div>
      ) : (
        <p className="convo-ask-hint">{t('ask.noPlan')}</p>
      )}
      {call.plan_cut && (
        <p className="convo-ask-hint">
          {t('ask.planCut')}{' '}
          <button type="button" className="link-btn" onClick={onScreen}>
            {t('convo.showScreen')}
          </button>
        </p>
      )}
      <Choices
        digest={digest}
        options={shown.options.filter((o) => !/^Tell Claude what to change$/i.test(o.label))}
        busy={busy}
        onAct={onAct}
        onPick={(n) => {
          const opt = shown.options.find((o) => o.n === n)
          const choice = opt ? (opt.desc ? `${opt.label} ${opt.desc}` : opt.label) : undefined
          drive((now) => step(withAlive(target, alive), now, [String(n)], (x) => x.kind !== 'plan', undefined, choice))
        }}
      />
      {(() => {
        const change = shown.options.find((o) => /^Tell Claude what to change$/i.test(o.label))
        // (Codex's has no such choice: "No, stay in Plan mode", then a message, is how a change is asked for.)
        if (!change && shown.options.some((o) => /^No, stay in Plan mode$/i.test(o.label))) return <p className="convo-ask-hint">{t('ask.codexPlanChange')}</p>
        return change && target.fill ? (
          <OwnBox label={t('own.change')} hint={t('own.changeHint')} keep={call.id ? `${target.key} ${call.id} plan` : undefined} busy={busy} onTyped={onTyped} onGo={(text) => drive((now) => ownWords(target, now, planChange(change.n), text, alive))} />
        ) : (
          <p className="convo-ask-hint">
            {t('ask.changeInTerminal')}
            <ToTerminal />
          </p>
        )
      })()}
    </div>
  )
}

// Choices as the screen shows them; one that lasts beyond this asks a second tap.
function Choices({ digest, options, busy, onPick, onAct }: { digest: string; options: ScreenOption[]; busy: boolean; onPick: (n: number) => void; onAct?: () => void }) {
  // (Asked again on this screen only: another one read meanwhile asks anew.)
  const [askedOn, setAskedOn] = useState({ n: -1, digest: '' })
  const asked = askedOn.digest === digest ? askedOn.n : -1
  const setAsked = (n: number) => setAskedOn({ n, digest })
  return (
    <div className="convo-ask-opts" role="group" aria-label={t('reply.choices')}>
      {options.map((o) => {
        const c = choiceText(o.label)
        const lasts = lasting(o.label)
        return (
          <button
            key={o.n}
            type="button"
            className={'convo-ask-opt' + (asked === o.n ? ' is-confirm' : '')}
            disabled={busy}
            onClick={() => {
              if (busy) return
              onAct?.()
              if (lasts && asked !== o.n) return setAsked(o.n)
              setAsked(-1)
              onPick(o.n)
            }}
          >
            <span className="convo-ask-key is-num" aria-hidden="true">{o.n}</span>
            <span className="convo-ask-what" title={c.original || undefined}>
              <span className="convo-ask-label">{c.text}</span>
              {lasts && <span className="convo-ask-desc is-lasting">{t(asked === o.n ? 'convo.askConfirm' : lasts === 'rule' ? 'convo.askRule' : 'convo.askMode')}</span>}
            </span>
          </button>
        )
      })}
    </div>
  )
}
