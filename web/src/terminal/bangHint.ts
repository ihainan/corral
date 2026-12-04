// Whether the chat composer should show Claude Code's `!` shell-mode warning
// beneath the input box. Claude Code enters shell mode only when `!` is the
// very first character of the message.
export function showClaudeBangHint(input: { draft: string; isClaude: boolean }): boolean {
  return input.isClaude && input.draft.startsWith('!')
}
