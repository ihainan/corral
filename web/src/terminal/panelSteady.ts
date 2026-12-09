import { ansiLines } from './ansi'
import { keepShown, steadily } from './steadyReply'

// Strip ANSI SGR/control sequences from a panel-screen snapshot to plain lines
// so steadyReply's countdown matcher (steadySame / countsDown) inspects the
// exact visible text.
export function plainPanelText(text: string): string {
  return ansiLines(text)
    .map((runs) => runs.map((r) => r.text).join(''))
    .join('\n')
}

// Remember a panel-screen snapshot under its active digest (look or panel
// digest) so settling keys on a counting-down Claude Code prompt can reuse
// steadyReply's steadySame retry check.
export function rememberPanelScreen(ansiText: string, digest: string): string {
  const plain = plainPanelText(ansiText)
  if (digest) keepShown({ text: plain, digest })
  return plain
}

// Send a settling panel key with the same countdown tolerance as ReplyDialog /
// InlineReply (steadyReply.steadily): retries only on screen_changed when the
// re-read screen passes steadySame (only the countdown ticked down).
export function sendPanelKeySteadily<R>(opts: {
  send: (body: { digest: string }) => Promise<R>
  look: () => Promise<{ text: string; digest: string }>
  digest: string
  retry: boolean
  alive?: () => boolean
}): Promise<R> {
  return steadily(
    opts.send,
    async () => {
      const s = await opts.look()
      return { text: plainPanelText(s.text), digest: s.digest }
    },
    { digest: opts.digest },
    opts.alive,
    opts.retry,
  ) as Promise<R>
}
