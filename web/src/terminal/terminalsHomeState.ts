export type TerminalsHomeState = 'loading' | 'error' | 'empty' | 'ready'

export function terminalsHomeViewState(
  sessions: readonly unknown[] | null,
  hasInitialError: boolean,
): TerminalsHomeState {
  if (sessions !== null) {
    return sessions.length === 0 ? 'empty' : 'ready'
  }
  return hasInitialError ? 'error' : 'loading'
}
