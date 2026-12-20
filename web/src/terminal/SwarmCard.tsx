import { t, type I18nKey } from '../i18n'
import type { ConvoSwarm } from './conversation'

const SWARM_CARD_ACTIONS = new Set(['add', 'model', 'kill', 'title'])

export function shouldShowSwarmCard(swarm?: ConvoSwarm): swarm is ConvoSwarm {
  if (!swarm) return false
  if (Array.isArray(swarm.members) && swarm.members.length > 0) return true
  if (!SWARM_CARD_ACTIONS.has((swarm.action || '').toLowerCase())) return false
  return Boolean(
    swarm.name ||
      swarm.title ||
      swarm.model ||
      swarm.workspace ||
      swarm.fork ||
      (swarm.count && swarm.count > 0) ||
      swarm.brief ||
      (Array.isArray(swarm.tasks) && swarm.tasks.length > 0) ||
      swarm.all,
  )
}

const ACTION_KEYS: Record<string, I18nKey> = {
  add: 'convo.swarm.action.add',
  status: 'convo.swarm.action.status',
  model: 'convo.swarm.action.model',
  kill: 'convo.swarm.action.kill',
  title: 'convo.swarm.action.title',
  models: 'convo.swarm.action.models',
}

const STATE_KEYS: Record<string, I18nKey> = {
  waiting: 'convo.swarm.state.waiting',
  working: 'convo.swarm.state.working',
  stopped: 'convo.swarm.state.stopped',
  killed: 'convo.swarm.state.killed',
}

export function SwarmCard({ swarm }: { swarm: ConvoSwarm }) {
  const action = (swarm.action || '').toLowerCase()
  const actionKey = Object.hasOwn(ACTION_KEYS, action) ? ACTION_KEYS[action] : undefined
  const actionLabel = actionKey ? t(actionKey) : swarm.action || t('convo.v.swarm')
  const actionTone = action === 'kill' ? ' is-danger' : action === 'add' ? ' is-accent' : ''
  const targetLabel = swarm.name
    ? swarm.count && swarm.count > 1
      ? `${swarm.name} ×${swarm.count}`
      : swarm.name
    : swarm.all && action === 'model'
      ? t('convo.swarm.all')
      : ''
  const members = swarm.members ?? []
  const tasks = swarm.tasks ?? []

  return (
    <div className="convo-swarm-card" data-swarm-action={action || undefined}>
      <div className="convo-swarm-head">
        <span className={'convo-swarm-action' + actionTone}>{actionLabel}</span>
        {targetLabel && <span className="convo-swarm-target">{targetLabel}</span>}
        {swarm.model && <span className="convo-swarm-pill is-model">{swarm.model}</span>}
        {swarm.workspace && (
          <span className="convo-swarm-pill">{t('convo.swarm.workspace', { w: swarm.workspace })}</span>
        )}
        {swarm.fork && (
          <span className="convo-swarm-pill">{t('convo.swarm.fork', { f: swarm.fork })}</span>
        )}
      </div>
      {swarm.title && <div className="convo-swarm-title">{swarm.title}</div>}
      {swarm.brief && <p className="convo-swarm-brief">{swarm.brief}</p>}
      {tasks.length > 0 && (
        <div className="convo-swarm-tasks">
          {tasks.map((tk, i) => (
            <span key={i} className="convo-swarm-task">
              {tk}
            </span>
          ))}
        </div>
      )}
      {members.length > 0 && (
        <div className="convo-swarm-roster">
          {members.map((m, i) => {
            const st = (m.state || '').toLowerCase()
            const stateKey = Object.hasOwn(STATE_KEYS, st) ? STATE_KEYS[st] : undefined
            const stateLabel = stateKey ? t(stateKey) : m.state || ''
            const stateClass = stateKey ? ` is-${st}` : ''
            return (
              <div key={`${m.name}-${i}`} className="convo-swarm-member" data-swarm-state={st || undefined}>
                <span className={'convo-swarm-dot' + stateClass} aria-hidden="true" />
                <span className="convo-swarm-member-name">{m.name}</span>
                {stateLabel && (
                  <span className={'convo-swarm-member-state' + stateClass}>{stateLabel}</span>
                )}
                {m.model && <span className="convo-swarm-member-model">{m.model}</span>}
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}
