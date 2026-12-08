import { normalizeSendText } from './sendText'

export interface ComposerPayloadPlan {
  normalized: string
  payload: string
  lineCount: number
  needsConfirm: boolean
}

// Prepares text from the terminal composer for delivery to the PTY.
// When the foreground program has not enabled bracketed paste mode, embedded
// line breaks become raw CR bytes that submit each line immediately; callers
// must ask the user to confirm before sending such multiline input.
export function planComposerSend(text: string, submit: boolean, bracketedPasteMode: boolean): ComposerPayloadPlan {
  const normalized = normalizeSendText(text)
  const hasNewline = normalized.includes('\n')
  const lineCount = normalized ? normalized.split('\n').length : 0
  let payload = normalized.replace(/\n/g, '\r')
  if (payload && bracketedPasteMode) payload = '\x1b[200~' + payload + '\x1b[201~'
  if (submit) payload += '\r'
  return {
    normalized,
    payload,
    lineCount,
    needsConfirm: !bracketedPasteMode && hasNewline,
  }
}
