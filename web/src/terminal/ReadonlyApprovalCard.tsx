import { t } from '../i18n'
import { agentName } from './askText'
import { normalizeReadonlySummary, type ReadonlyApprovalSummary } from './readonlyApprovalLogic'

export interface ReadonlyApprovalCardProps {
  agent?: string
  summary?: ReadonlyApprovalSummary | null
  onOpenTerminal?: () => void
  fresh?: boolean
  inDialog?: boolean
}

// A+ read-only approval card for agents without reliable log call IDs
// (Antigravity, Devin in Phase A, OpenCode 2.0-2.4 standalone, unverified
// versions, and evidence-conflict cases). Displays only trustworthy tool/command/
// cwd details (or an explicit incomplete notice) and a single "Open terminal"
// button — never renders approve/deny/choice buttons or terminal key replay UI.
export function ReadonlyApprovalCard({
  agent,
  summary,
  onOpenTerminal,
  fresh = false,
  inDialog = false,
}: ReadonlyApprovalCardProps) {
  const details = normalizeReadonlySummary(summary)
  const label = agentName(agent)
  const heading = t('approval.readonlyTitle', { agent: label })
  const desc = t('approval.readonlyDesc')

  const inner = (
    <>
      <div className="convo-ask-ro-head">
        <div className="convo-ask-q">{heading}</div>
        <p className="convo-ask-ro-desc">{desc}</p>
      </div>
      {details.complete ? (
        <div className="convo-ask-ro-body">
          <dl className="convo-ask-ro-meta">
            <div className="convo-ask-ro-row">
              <dt>{t('approval.readonlyTool')}</dt>
              <dd>
                <code className="convo-ask-ro-code">{details.toolName}</code>
              </dd>
            </div>
            {details.cwd && (
              <div className="convo-ask-ro-row">
                <dt>{t('approval.readonlyCwd')}</dt>
                <dd>
                  <code className="convo-ask-ro-path">{details.cwd}</code>
                </dd>
              </div>
            )}
          </dl>
          <div className="convo-ask-ro-cmd-wrap">
            <div className="convo-ask-ro-cmd-label">{t('approval.readonlyCommand')}</div>
            <pre className="convo-pre convo-ask-block convo-ask-ro-cmd">{details.command}</pre>
          </div>
        </div>
      ) : (
        <div className="convo-ask-ro-incomplete" role="note">
          <p className="convo-ask-ro-incomplete-text">{t('approval.readonlyIncomplete')}</p>
        </div>
      )}
      {onOpenTerminal && (
        <div className="convo-ask-ro-actions">
          <button
            type="button"
            className="btn btn-primary convo-ask-ro-open"
            onClick={() => onOpenTerminal()}
          >
            {t('convo.openTerminal')}
          </button>
        </div>
      )}
    </>
  )

  if (inDialog) {
    return <div className="convo-ask-ro is-dialog">{inner}</div>
  }

  return (
    <div
      className={'convo-ask convo-ask-ro' + (fresh ? ' is-new' : '')}
      role="group"
      aria-label={heading}
    >
      {inner}
    </div>
  )
}
