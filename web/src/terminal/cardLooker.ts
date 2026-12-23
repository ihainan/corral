// When Claude Code's card above its box is looked for (see cardNotice.tsx and
// plans/headsup-card.md), kept apart from React so that its times can be
// tried on a clock of the test's own: after a turn's end, every minute while
// the page is in front, when it comes to the front again, after a key pressed.

// (ms) After a turn's end (the suggestion's looks, at 1.5, 4 and 9 s while it
// finds none, bring it too: see shared); every minute; after a key pressed
// (its explanation takes a while). A look of its own on the turn's or the
// minute's time is let go where one, shared or not, began RECENT before.
export const AFTER_TURN = [4000, 9000, 20000, 40000]
export const RECENT = 2500
export const EVERY = 60000
export const AFTER_PRESS = [500, 1500, 4000, 9000, 15000]

export interface LookerEnv<C, M = undefined> {
  // Optional snapshot captured synchronously when a look begins (for SWR write tokens & scope isolation).
  capture?: () => M
  // One look: the card there, or null for none; a throw is a failed look.
  fetch: (meta?: M) => Promise<C | null>
  // (Not to look now: the page not in front, say.)
  away: () => boolean
  setTimeout: (f: () => void, ms: number) => unknown
  clearTimeout: (t: unknown) => void
  setInterval: (f: () => void, ms: number) => unknown
  clearInterval: (t: unknown) => void
  now: () => number
  // What a look found (the card, or null), or that it failed (stale: the
  // card shown as it was, not to be answered).
  found: (card: C | null, meta?: M) => void
  failed: () => void
}

export interface CardLooker<C> {
  // Another conversation ('' none): nothing of the last one's, looked for now.
  bind: (key: string, opts?: { skipImmediateLook?: boolean }) => void
  // A turn ended (the suggestion's looks done): looked for later too.
  turnEnded: () => void
  // A key was pressed: followed while it takes effect.
  pressed: () => void
  // The page came to the front again.
  shown: () => void
  look: () => void
  // A look of another's (the suggestion's, the card in its answer) begun:
  // its answer taken as one of these looks' is (only the latest begun);
  // null where none is to be looked for.
  shared: () => { took: (card: C | null) => void; failed: () => void } | null
  stop: () => void
}

export function cardLooker<C, M = undefined>(env: LookerEnv<C, M>): CardLooker<C> {
  let key = ''
  let n = 0 // (each look's number: only the latest one's answer is taken)
  let every: unknown = null
  let turn: unknown[] = []
  let press: unknown[] = []
  let began = -Infinity // (when the last look, shared or not, began)
  const clear = (ts: unknown[]) => ts.forEach((t) => env.clearTimeout(t))
  // (A look begun: what to do with its answer, only if still the latest.)
  const begin = () => {
    const k = key
    const m = ++n
    const meta = env.capture?.()
    began = env.now()
    return {
      meta,
      took: (c: C | null) => {
        if (key === k && n === m) env.found(c, meta)
      },
      failed: () => {
        if (key === k && n === m) env.failed()
      },
    }
  }
  const look = () => {
    if (!key || env.away()) return
    const b = begin()
    env.fetch(b.meta).then(b.took, b.failed)
  }
  // (On a time of its own: not where another look began a moment ago.)
  const lookUnlessRecent = () => {
    if (env.now() - began >= RECENT) look()
  }
  const stop = () => {
    if (every !== null) env.clearInterval(every)
    every = null
    clear(turn)
    clear(press)
    turn = []
    press = []
  }
  return {
    bind(k, opts) {
      stop()
      key = k
      n++
      if (!k) return
      if (!opts?.skipImmediateLook) look()
      every = env.setInterval(lookUnlessRecent, EVERY)
    },
    turnEnded() {
      if (!key) return
      clear(turn)
      turn = AFTER_TURN.map((ms) => env.setTimeout(lookUnlessRecent, ms))
    },
    pressed() {
      if (!key) return
      clear(press)
      press = AFTER_PRESS.map((ms) => env.setTimeout(look, ms))
    },
    shown() {
      if (!env.away()) look()
    },
    look,
    shared() {
      return key ? begin() : null
    },
    stop() {
      stop()
      key = ''
      n++
    },
  }
}
