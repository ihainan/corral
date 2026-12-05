import type { HostChoices, OpenChoice } from '../api'

type RunningSession = HostChoices['running'][number]
type HerdrChoiceSession = HostChoices['choose']['herdr_sessions'][number]
type TmuxChoiceSession = HostChoices['choose']['tmux_sessions'][number]

function plainHerdrName(name?: string, isDefault = false): string {
  return isDefault || !name || name === 'default' ? '' : name
}

export function isSessionAlreadyOpen(
  running: RunningSession[],
  kind: 'herdr' | 'tmux',
  name: string,
  isDefault = false,
): boolean {
  return running.some(
    (r) =>
      r.kind === kind &&
      (kind === 'herdr'
        ? plainHerdrName(r.name) === plainHerdrName(name, isDefault)
        : (r.name ?? '') === name),
  )
}

export function filterUnopenedPickerSessions(found: HostChoices): {
  herdr: HerdrChoiceSession[]
  tmux: TmuxChoiceSession[]
} {
  return {
    herdr: found.choose.herdr_sessions.filter((s) => !isSessionAlreadyOpen(found.running, 'herdr', s.name, s.default)),
    tmux: found.choose.tmux_sessions.filter((s) => !isSessionAlreadyOpen(found.running, 'tmux', s.name)),
  }
}

export function openAnotherTabChoice(r: RunningSession): OpenChoice | null {
  if (r.kind === 'tmux' && r.name) return { kind: 'tmux', name: r.name }
  if (r.kind === 'herdr') return { kind: 'herdr', name: r.name || 'default' }
  return null
}
