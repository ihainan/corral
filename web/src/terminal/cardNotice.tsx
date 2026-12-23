import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useEffectOnChange } from '../shown'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { api, ApiError, authGen, errorText } from '../api'
import { t, type I18nKey } from '../i18n'
import { cardLooker } from './cardLooker'
import { readSessionsNow } from './agents'
import { isPaneOwnershipErrorCode } from './busyCode'
import { CARD_SWR_FRESH_MS, claudeCardSwrCache, formatSwrKey, type SwrWriteToken } from './swrCache'
import {
  activeBusyKey,
  expireCardSettle,
  failCardPress,
  finishCardPress,
  hydrateCachedCard,
  initialCardState,
  pollCardFailed,
  pollCardFound,
  resetCardState,
  SETTLE_MS,
  startCardPress,
  visibleCard,
  type CardViewState,
  type ClaudeCard,
} from './cardState'

export type { ClaudeCard }

// Claude Code's card above its input box (its you-should-know plugin: "Heads
// up", "You should know"), read off the pane's screen by the gateway (see
// internal/web/convo_card.go and plans/headsup-card.md) and shown over the
// composer, folded to a line; its keys pressed from here where the gateway
// finds the card and an empty box as shown.

type Body = { pane: string; pid: number; start: number; session: string }

const REFUSED: Record<string, I18nKey> = {
  card_gone: 'card.gone',
  card_changed: 'card.changed',
  screen_changed: 'card.changed',
  card_box_typed: 'card.typed',
  card_unreadable: 'card.unreadable',
  card_just_pressed: 'card.justPressed',
  agent_waiting: 'card.waiting',
}

export function invalidateClaudeCardScope(
  sid: string,
  body: Body | null | undefined,
  gen = 0,
  accountGen = authGen(),
): void {
  if (!sid || !body) return
  claudeCardSwrCache.invalidate(
    formatSwrKey({
      accountGen,
      sessionId: sid,
      pane: body.pane,
      pid: body.pid,
      start: body.start,
      agentSession: body.session,
      gen,
    }),
  )
}

// useClaudeCard: the card of the conversation in front (key: which one; ''
// none), looked for on its own times (cardLooker.ts); shared: a look of the
// suggestion's begun, the card in its answer to be taken in.
// Uses bounded account/bind/gen-isolated SWR caching for instant re-entry on
// hot conversation switches; interactive presses, approvals, and manual
// refreshes always invalidate cache and perform live requests.
export function useClaudeCard(
  sid: string,
  key: string,
  turnKey: string,
  body: () => Body | null,
  swrOpts?: { gen?: number; revSig?: string },
) {
  const gen = swrOpts?.gen ?? 0
  const revSig = swrOpts?.revSig ?? turnKey
  const swrKeyOf = (targetSid: string, b: Body | null, targetGen: number, account: number): string =>
    targetSid && b
      ? formatSwrKey({
          accountGen: account,
          sessionId: targetSid,
          pane: b.pane,
          pid: b.pid,
          start: b.start,
          agentSession: b.session,
          gen: targetGen,
        })
      : ''

  const [view, setView] = useState<CardViewState>(() => {
    if (!key) return initialCardState()
    const cacheKey = swrKeyOf(sid, body(), gen, authGen())
    const cached = claudeCardSwrCache.read(cacheKey, Date.now(), { freshMs: CARD_SWR_FRESH_MS, revSig })
    return cached.hit ? hydrateCachedCard(initialCardState(), cached.value ?? null, cached.fresh, cached.fetchedAt) : initialCardState()
  })
  const viewRef = useRef(view)
  viewRef.current = view
  const commit = useCallback((next: CardViewState) => {
    viewRef.current = next
    setView(next)
  }, [])
  const update = useCallback((fn: (s: CardViewState) => CardViewState) => {
    const next = fn(viewRef.current)
    if (next !== viewRef.current) {
      viewRef.current = next
      setView(next)
    }
    return next
  }, [])
  const now = useRef({ sid, body, gen, revSig, key })
  now.current = { sid, body, gen, revSig, key }
  type LookMeta = {
    reqAccount: number
    reqSid: string
    reqBody: Body | null
    reqKey: string
    reqRev: string
    cacheKey: string
    writeToken: SwrWriteToken
  }
  const looker = useMemo(
    () =>
      cardLooker<ClaudeCard, LookMeta>({
        capture: () => {
          const reqAccount = authGen()
          const reqSid = now.current.sid
          const reqBody = now.current.body()
          const reqKey = now.current.key
          const reqRev = now.current.revSig
          const cacheKey = swrKeyOf(reqSid, reqBody, now.current.gen, reqAccount)
          return {
            reqAccount,
            reqSid,
            reqBody,
            reqKey,
            reqRev,
            cacheKey,
            writeToken: claudeCardSwrCache.beginRequest(cacheKey),
          }
        },
        fetch: (meta) => {
          const reqSid = meta ? meta.reqSid : now.current.sid
          const reqBody = meta ? meta.reqBody : now.current.body()
          // (for=card: said apart from the suggestion's own looks, in the gateway's log and the tests; not read.)
          // Do NOT write SWR cache here before cardLooker validates request sequence; commit happens in `found` only.
          return api<{ card?: ClaudeCard }>('POST', `/api/sessions/${reqSid}/conversation/suggestion?for=card`, reqBody, { timeoutMs: 20000 }).then(
            (r) => r.card ?? null,
          )
        },
        // (Not now: the page not in front, or nothing to look at.)
        away: () => document.hidden || !now.current.body(),
        setTimeout: (f, ms) => setTimeout(f, ms),
        clearTimeout: (t) => clearTimeout(t as ReturnType<typeof setTimeout>),
        setInterval: (f, ms) => setInterval(f, ms),
        clearInterval: (t) => clearInterval(t as ReturnType<typeof setInterval>),
        now: () => Date.now(),
        found: (c, meta) => {
          const tsNow = Date.now()
          if (meta) {
            // Invalidation epoch & request-order guard applies to BOTH cache and UI:
            // a response rejected by commit() (e.g. invalidated by approval/clear/press or
            // overtaken by a newer request) must NEVER revive a stale card in the UI.
            if (authGen() !== meta.reqAccount) return
            if (meta.cacheKey) {
              const committed = claudeCardSwrCache.commit(meta.writeToken, c, tsNow, meta.reqRev)
              if (!committed) return
            }
            if (now.current.key !== meta.reqKey) return
          }
          update((s) => pollCardFound(s, c, tsNow))
        },
        failed: () => update((s) => pollCardFailed(s)),
      }),
    [update],
  )
  useEffect(() => () => looker.stop(), [looker])
  // Another conversation: hydrate from SWR cache if available (stale when expired/rev-mismatched), else reset cleanly.
  // (Not as it is shown again from a tab behind with the same key, the card kept.)
  useEffectOnChange(() => {
    if (!key) {
      commit(resetCardState(viewRef.current))
      return
    }
    const cacheKey = swrKeyOf(now.current.sid, now.current.body(), now.current.gen, authGen())
    const cached = claudeCardSwrCache.read(cacheKey, Date.now(), { freshMs: CARD_SWR_FRESH_MS, revSig: now.current.revSig })
    if (cached.hit) {
      commit(hydrateCachedCard(resetCardState(viewRef.current), cached.value ?? null, cached.fresh, cached.fetchedAt))
    } else {
      commit(resetCardState(viewRef.current))
    }
  }, [key])
  useLayoutEffect(() => {
    if (!key) return
    const cacheKey = swrKeyOf(now.current.sid, now.current.body(), now.current.gen, authGen())
    const cached = claudeCardSwrCache.read(cacheKey, Date.now(), { freshMs: CARD_SWR_FRESH_MS, revSig: now.current.revSig })
    if (cached.hit) {
      commit(hydrateCachedCard(viewRef.current, cached.value ?? null, cached.fresh, cached.fetchedAt))
    } else if (viewRef.current.card !== null) {
      // Preserve an in-flight card press (`pending`) or an undisplayed press
      // failure (`error`) on the same bound conversation so hiding/re-showing
      // <Activity> does not drop its opId or error banner; mark `stale: true`
      // so the unverified card stays non-interactive until live poll confirms.
      if (viewRef.current.pending || viewRef.current.error) {
        commit({ ...viewRef.current, stale: true })
      } else {
        commit(resetCardState(viewRef.current))
      }
    }
  }, [key, commit])
  useEffect(() => {
    let skipImmediateLook = false
    if (key) {
      const cacheKey = swrKeyOf(now.current.sid, now.current.body(), now.current.gen, authGen())
      const cached = claudeCardSwrCache.read(cacheKey, Date.now(), { freshMs: CARD_SWR_FRESH_MS, revSig: now.current.revSig })
      if (cached.hit) {
        skipImmediateLook = cached.fresh
      }
    }
    looker.bind(key, { skipImmediateLook })
    const onSeen = () => looker.shown()
    document.addEventListener('visibilitychange', onSeen)
    return () => document.removeEventListener('visibilitychange', onSeen)
  }, [key, looker])
  // After a turn's end.
  useEffect(() => {
    if (key && turnKey) looker.turnEnded()
  }, [key, turnKey, looker])
  // End the settle window if the card never changed or disappeared on its own.
  const settleUntil = view.pending?.phase === 'settling' ? view.pending.until : 0
  useEffect(() => {
    if (!settleUntil) return
    const wait = Math.max(0, settleUntil - Date.now())
    const timer = window.setTimeout(() => update((s) => expireCardSettle(s, Date.now())), wait)
    return () => clearTimeout(timer)
  }, [settleUntil, update])
  // (A look of the suggestion's begun, the card in its answer: see cardLooker's shared.)
  const shared = useCallback(() => looker.shared(), [looker])
  const refresh = useCallback(() => {
    invalidateClaudeCardScope(now.current.sid, now.current.body(), now.current.gen)
    looker.look()
  }, [looker])
  const clear = useCallback(() => {
    invalidateClaudeCardScope(now.current.sid, now.current.body(), now.current.gen)
    commit(resetCardState(viewRef.current))
  }, [commit])
  const press = useCallback(
    async (k: string, label = ''): Promise<void> => {
      const b = now.current.body()
      if (!b) return
      const cur = viewRef.current
      const started = startCardPress(cur, k, label)
      if (!started.accepted || !cur.card) return
      const target = cur.card
      // Redline: interactive card presses immediately invalidate SWR cache and execute live.
      invalidateClaudeCardScope(now.current.sid, b, now.current.gen)
      commit(started.state)
      try {
        await api(
          'POST',
          `/api/sessions/${now.current.sid}/conversation/card`,
          { ...b, key: k, card: { state: target.state, tag: target.tag ?? '', text: target.text, choices: target.choices ?? [] } },
          { timeoutMs: 20000 },
        )
        const after = update((s) => finishCardPress(s, started.pressId, Date.now(), SETTLE_MS))
        if (after.pending?.id === started.pressId) looker.pressed()
      } catch (e) {
        const code = e instanceof ApiError ? e.code : ''
        const msg = e instanceof ApiError && Object.hasOwn(REFUSED, e.code) ? t(REFUSED[e.code]) : errorText(e)
        update((s) => failCardPress(s, started.pressId, code, msg))
        if (isPaneOwnershipErrorCode(code)) readSessionsNow()
        if (code === 'card_changed' || code === 'screen_changed') looker.look()
      }
    },
    [commit, update, looker],
  )
  const ts = Date.now()
  return {
    card: visibleCard(view, ts),
    stale: view.stale,
    busyKey: activeBusyKey(view, ts),
    error: view.error,
    errorSeq: view.errorSeq,
    shared,
    refresh,
    clear,
    press,
  }
}

const LABELS: Record<string, I18nKey> = {
  'Learn more': 'card.learn',
  'Knew this already': 'card.knew',
  'Know this already': 'card.knew',
  Dismiss: 'card.dismiss',
  Understood: 'card.understood',
  'Chat in main session': 'card.chat',
  Disable: 'card.disable',
  Helpful: 'card.helpful',
  'Not helpful': 'card.notHelpful',
  'Didn’t read': 'card.unread',
  "Didn't read": 'card.unread',
  OK: 'card.ok',
}
const TAGS: Record<string, I18nKey> = { 'Heads up': 'card.headsUp', 'You should know': 'card.shouldKnow' }

export function CardNotice({
  card,
  stale,
  busyKey,
  error,
  errorSeq,
  onPress,
}: {
  card: ClaudeCard
  stale: boolean
  busyKey?: string | null
  error?: string
  errorSeq?: number
  onPress: (key: string, label: string) => Promise<void>
}) {
  // (Folded to a line at first; opened again for the same words. Opened by
  // itself once "Learn more" was pressed: its explanation is what was asked,
  // or when a dismissed card is restored because the background press failed.)
  const [open, setOpen] = useState(() => !!error)
  const openFor = useRef<string | null>(null)
  useEffect(() => {
    if (openFor.current !== null && openFor.current !== card.text) {
      setOpen(true)
      openFor.current = null
    }
  }, [card.text])
  useEffect(() => {
    if (error) setOpen(true)
  }, [error, errorSeq])
  const busy = !!busyKey
  const tag = card.tag ? (Object.hasOwn(TAGS, card.tag) ? t(TAGS[card.tag]) : card.tag) : ''
  const first = card.text.split('\n')[0]
  const why = stale ? t('card.stale') : !card.actionable ? t('card.unreadable') : !card.empty ? t('card.typed') : ''
  const state = card.state === 'making' ? t('card.making') : card.state === 'folded' ? t('card.folded') : ''
  return (
    <div className={'claude-card' + (open ? ' is-open' : '')} role="note">
      <button type="button" className="claude-card-head" aria-expanded={open} onClick={() => setOpen(!open)}>
        <span className="claude-card-star" aria-hidden="true">
          ✦
        </span>
        {tag && <span className="claude-card-tag">{tag}</span>}
        {/* (Opened, its words are under it whole: not a cut line of them here too.) */}
        <span className="claude-card-first">{state || (open ? '' : first)}</span>
        {open ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
      </button>
      {open && (
        <div className="claude-card-body">
          {!state && <p className="claude-card-text">{card.text}</p>}
          {!!card.choices?.length && (
            <div className="claude-card-keys">
              {card.choices.map((c) => {
                const pressing = busyKey === c.key
                return (
                  <button
                    key={c.key}
                    type="button"
                    className={'btn btn-ghost claude-card-key' + (pressing ? ' is-busy' : '')}
                    aria-busy={pressing || undefined}
                    disabled={!!why || busy}
                    onClick={() => {
                      if (c.label === 'Learn more') openFor.current = card.text
                      void onPress(c.key, c.label)
                    }}
                  >
                    {pressing ? t('card.sending') : Object.hasOwn(LABELS, c.label) ? t(LABELS[c.label]) : c.label}
                  </button>
                )
              })}
            </div>
          )}
          {(why || error) && <p className="claude-card-why">{error || why}</p>}
        </div>
      )}
    </div>
  )
}
