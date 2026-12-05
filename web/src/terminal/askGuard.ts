import { readAskScreen } from './askScreen'
import { asksQuestion, choices, codexAsk, devinAsk, promptBlock } from './menu'

// Cooldown after submitting an approval/question answer so a rapid second click
// (e.g. thinking the first click did not register) cannot accidentally trigger
// another option such as a lasting allow rule.
export const ASK_SUBMIT_COOLDOWN_MS = 1000

export function isAskCooldownActive(lastSubmitAt: number, now: number): boolean {
  return lastSubmitAt > 0 && now >= lastSubmitAt && now - lastSubmitAt < ASK_SUBMIT_COOLDOWN_MS
}

export function remainingAskCooldownMs(lastSubmitAt: number, now: number): number {
  if (!isAskCooldownActive(lastSubmitAt, now)) return 0
  return ASK_SUBMIT_COOLDOWN_MS - (now - lastSubmitAt)
}

// Decides whether a freshly re-read terminal screen still displays an active
// prompt/question after a `not_waiting` refusal:
// - 'in_terminal': the prompt is still visible on screen, so the selection did
//   not reach the terminal and the user should be directed to the terminal.
// - 'dismiss': the screen no longer shows a prompt (or could not be read as
//   waiting), so the card can collapse and the list can refresh.
export function classifyNotWaitingScreen(screen: { text: string } | null | undefined, agent?: string): 'dismiss' | 'in_terminal' {
  const text = screen?.text ?? ''
  if (!text.trim()) return 'dismiss'
  if (choices(text, agent).length > 0) return 'in_terminal'
  if (readAskScreen(text).kind !== 'unknown') return 'in_terminal'
  if (promptBlock(text) !== null) return 'in_terminal'
  if (agent === 'codex' && codexAsk(text) !== null) return 'in_terminal'
  if (agent === 'devin' && devinAsk(text) !== null) return 'in_terminal'
  if (asksQuestion(text)) return 'in_terminal'
  return 'dismiss'
}

export type AskKeyDecision =
  | { action: 'choose'; key: string }
  | { action: 'blur' }
  | { action: 'ignore' }

// Resolves a keyboard shortcut pressed while the approval card has focus.
// Esc only leaves card focus (consistent with Esc dismissing popups/focus
// across the app) instead of sending a destructive refusal to the agent.
export function resolveAskAnswerKey(key: string, choiceKeys: readonly string[]): AskKeyDecision {
  if (key === 'Escape') return { action: 'blur' }
  if (choiceKeys.includes(key)) return { action: 'choose', key }
  return { action: 'ignore' }
}
