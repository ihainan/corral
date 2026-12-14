import type { ReplyTarget } from './ReplyDialog'

type Screen = { text: string; digest: string; cut?: boolean; cols?: number; instance_id?: string }
import { codexCursor, codexQuestionKey, codexSameQuestion } from './menu'
import { ApiError } from '../api'
import { isCorraldUnknownResult } from '../corraldLogic'
import { normalizeInlineText } from './sendText'

// A Codex question (request_user_input) answered with the person's own
// words: its cursor taken to a choice by the arrows (each step read back
// from its screen), then the words, then Enter. Codex takes words typed
// there as that choice's notes ("answer: None of the above, note: …"):
// a choice's number would choose it at once, with none.
//
// NotAsShown: nothing pressed yet, the screen other than shown. Unsure: a
// key went, what it did not seen (the cursor may have moved; nothing is
// answered without the words and Enter). MaybeAnswered: the words and
// Enter sent, no answer back: it may have been answered.

export class NotAsShown extends Error {}
export class Unsure extends Error {}
export class MaybeAnswered extends Error {}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

// (The same question: its words, which of how many, and its choices as drawn,
// whole — another of the same words with other choices is not answered by
// number — review p11-2, p11b-2.)
const qOf = codexQuestionKey

// (Refused before anything was pressed: the gateway said so.)
const refused = (e: unknown) => e instanceof ApiError && !isCorraldUnknownResult(e) && [400, 403, 404, 409, 429].includes(e.status)

export async function codexAnswerWith(target: ReplyTarget, from: Screen, n: number, words: string, alive: () => boolean): Promise<void> {
  const clean = normalizeInlineText(words).trim()
  if (!clean) throw new ApiError(400, 'text_invalid', 'the reply text is empty or cannot be sent')
  const q0 = qOf(from.text)
  if (!q0) throw new NotAsShown()
  const sameQ = (x: Screen) => qOf(x.text) === q0 || codexSameQuestion(from.text, x.text, from.cols ?? 0, x.cols ?? 0)
  const inst0 = from.instance_id?.trim() || ''
  let s = from
  let pressed = false
  // (One key at a time, each read back before the next: a key never goes to
  // a screen not seen to be this question's — review p11-3.)
  for (let guard = 0; guard < 12; guard++) {
    const cur = codexCursor(s.text)
    if (cur === undefined) throw pressed ? new Unsure() : new NotAsShown()
    if (cur === n) break
    if (!alive()) throw pressed ? new Unsure() : new NotAsShown()
    const keys = [n > cur ? 'down' : 'up']
    const want = cur + (n > cur ? 1 : -1)
    try {
      await target.reply({ digest: s.digest, ...(inst0 ? { instance_id: inst0 } : {}), keys, once: true })
    } catch (e) {
      if (isCorraldUnknownResult(e)) throw e
      if (refused(e)) {
        if (!pressed && e instanceof ApiError && e.code !== 'screen_changed') throw e
        throw pressed ? new Unsure() : new NotAsShown()
      }
      throw new Unsure()
    }
    pressed = true
    // (Read back until the cursor is seen where it was taken: some three seconds.)
    let got: Screen | null = null
    const until = Date.now() + 3500
    for (let i = 0; Date.now() < until; i++) {
      await sleep(i === 0 ? 150 : 250)
      let x: Screen
      try {
        x = await target.screen()
      } catch {
        continue
      }
      if ((x.instance_id?.trim() || '') !== inst0) {
        throw new NotAsShown()
      }
      if (sameQ(x) && codexCursor(x.text) === want) {
        got = x
        break
      }
    }
    if (!got) throw new Unsure()
    s = got
  }
  if ((s.instance_id?.trim() || '') !== inst0) throw new NotAsShown()
  if (codexCursor(s.text) !== n || !sameQ(s)) throw pressed ? new Unsure() : new NotAsShown()
  if (!alive()) throw pressed ? new Unsure() : new NotAsShown()
  try {
    await target.reply({ digest: s.digest, ...(inst0 ? { instance_id: inst0 } : {}), text: clean, once: true })
  } catch (e) {
    if (isCorraldUnknownResult(e)) throw e
    if (e instanceof ApiError && (e.code === 'text_invalid' || e.code === 'text_too_long')) throw e
    if (refused(e)) {
      if (!pressed && e instanceof ApiError && e.code !== 'screen_changed') throw e
      throw pressed ? new Unsure() : new NotAsShown()
    }
    throw new MaybeAnswered()
  }
}
