import { t } from '../i18n'

// What the gateway says when Claude Code's input box is not this
// conversation's (a subagent's shown in front, a list holding the keys, no
// box seen): nothing typed, or typed and no Enter — plans/send-view.md.
// null for any other refusal.
export function viewRefusal(code: string | undefined): string | null {
  switch (code) {
    case 'subagent_view':
      return t('convo.err.subagentView')
    case 'subagent_detail':
      return t('convo.err.subagentDetail')
    case 'transcript_view':
      return t('convo.err.transcriptView')
    case 'other_view':
      return t('convo.err.otherView')
    case 'workspace_trust':
      return t('convo.err.workspaceTrust')
    case 'proactive_feedback':
      return t('convo.err.proactiveFeedback')
    case 'auth_required':
      return t('convo.err.authRequired')
    case 'no_input':
      return t('convo.err.noInput')
    case 'typed_other_view':
      return t('convo.err.typedOtherView')
  }
  return null
}

// Show a floating top toast for send failures only when the conversation is no
// longer the active view; otherwise keep the feedback solely in the inline
// banner above the composer so the header title is never covered and errors do
// not duplicate.
export function shouldToastSendError(opts: { sameBind: boolean; active: boolean }): boolean {
  return !(opts.sameBind && opts.active)
}

const TERMINAL_ACTION_CODES = new Set([
  'no_input',
  'no_screen',
  'cannot_verify',
  'subagent_view',
  'subagent_detail',
  'transcript_view',
  'other_view',
  'workspace_trust',
  'auth_required',
  'draft',
  'box_draft',
  'agent_waiting',
  'picker',
  'typed_check_failed',
])

export function needsTerminalActionOnSendError(code: string | undefined): boolean {
  return !!code && TERMINAL_ACTION_CODES.has(code)
}
