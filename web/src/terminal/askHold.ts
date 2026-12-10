// Brief hold for recognized AskUserQuestion dialogs (question or review page)
// in InlineReply so a single mid-redraw / half-drawn terminal frame does not
// flash the card into "loading" or raw terminal fallback.

export const ASK_HOLD_MS = 1500
export const ASK_HOLD_POLL_DELAYS = [250, 550, 950, 1300] as const

export interface AskHoldScreen {
  text: string
  digest: string
  cut?: boolean
  instance_id?: string
  instance_status?: string
  prompt_kind?: string
}

export type AskFrameKind = 'ask' | 'other' | 'unrecognized'

export interface AskHoldState<S extends AskHoldScreen = AskHoldScreen> {
  paintKey: string
  held: S | null
  // Unfinished log AskUserQuestion call id backing `held`, or null when drawn from screen.
  heldCallId: string | null
  // Completed log AskUserQuestion call id already present when `held` was recorded,
  // so a newly completed AskUserQuestion call ends a screen-drawn hold immediately.
  doneCallKey: string | null
  // Timestamp when the current unbroken run of unrecognized frames began.
  unrecognizedSince: number | null
  // True once the unrecognized run has lasted >= holdMs (cleared by a recognized frame or reset).
  expired: boolean
}

export interface AskHoldInput<S extends AskHoldScreen = AskHoldScreen> {
  paintKey: string
  screen: S | null
  frameKind: AskFrameKind
  activeCallId: string | null
  doneCallKey: string | null
  invalidate: boolean
  now: number
  holdMs?: number
}

export interface AskHoldResolution<S extends AskHoldScreen = AskHoldScreen> {
  state: AskHoldState<S>
  screen: S | null
  holding: boolean
  remainingMs: number
}

export function initialAskHold<S extends AskHoldScreen = AskHoldScreen>(paintKey = ''): AskHoldState<S> {
  return {
    paintKey,
    held: null,
    heldCallId: null,
    doneCallKey: null,
    unrecognizedSince: null,
    expired: false,
  }
}

export function resolveAskHold<S extends AskHoldScreen = AskHoldScreen>(
  prev: AskHoldState<S>,
  input: AskHoldInput<S>,
): AskHoldResolution<S> {
  if (input.invalidate) {
    return {
      state: initialAskHold<S>(input.paintKey),
      screen: input.screen,
      holding: false,
      remainingMs: 0,
    }
  }

  const sameWait = prev.paintKey === input.paintKey
  const sameActiveCall = prev.heldCallId === null || prev.heldCallId === input.activeCallId
  const newlyDoneCall = input.doneCallKey !== null && input.doneCallKey !== prev.doneCallKey
  const base = sameWait && sameActiveCall && !newlyDoneCall ? prev : initialAskHold<S>(input.paintKey)

  if (!input.screen) {
    return { state: base, screen: null, holding: false, remainingMs: 0 }
  }

  if (input.frameKind === 'ask') {
    return {
      state: {
        paintKey: input.paintKey,
        held: input.screen,
        heldCallId: input.activeCallId,
        doneCallKey: input.doneCallKey,
        unrecognizedSince: null,
        expired: false,
      },
      screen: input.screen,
      holding: false,
      remainingMs: 0,
    }
  }

  if (input.frameKind === 'other') {
    return {
      state: initialAskHold<S>(input.paintKey),
      screen: input.screen,
      holding: false,
      remainingMs: 0,
    }
  }

  // Unrecognized frame: first opening (no recognized frame yet for this wait)
  // or already expired -> keep existing loading/fallback behavior.
  if (!base.held || base.expired) {
    return { state: base, screen: input.screen, holding: false, remainingMs: 0 }
  }

  const limit = input.holdMs ?? ASK_HOLD_MS
  const since = base.unrecognizedSince ?? input.now
  const elapsed = Math.max(0, input.now - since)
  if (elapsed >= limit) {
    return {
      state: {
        paintKey: input.paintKey,
        held: null,
        heldCallId: null,
        doneCallKey: null,
        unrecognizedSince: since,
        expired: true,
      },
      screen: input.screen,
      holding: false,
      remainingMs: 0,
    }
  }

  return {
    state: {
      paintKey: input.paintKey,
      held: base.held,
      heldCallId: base.heldCallId,
      doneCallKey: base.doneCallKey,
      unrecognizedSince: since,
      expired: false,
    },
    screen: base.held,
    holding: true,
    remainingMs: limit - elapsed,
  }
}
