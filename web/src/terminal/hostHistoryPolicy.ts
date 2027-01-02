export function hostHistorySupported(agent?: string): boolean {
  const kind = (agent ?? 'claude').trim().toLowerCase()
  return kind === '' || kind === 'claude' || kind === 'agy'
}
