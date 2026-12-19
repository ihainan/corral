import { t } from '../i18n'
import { agentName } from './askText'
import {
  normalizeReadonlySummary,
  type ReadonlyApprovalAsk,
  type ReadonlyApprovalSummary,
} from './readonlyApprovalLogic'

export interface ReadonlyApprovalCardProps {
  agent?: string
  summary?: ReadonlyApprovalSummary | null
  asks?: ReadonlyApprovalAsk[] | null
  onOpenTerminal?: () => void
  fresh?: boolean
  inDialog?: boolean
}

// A+ read-only approval card for agents without reliable log call IDs
// (Antigravity, Devin in Phase A, OpenCode 2.0-2.4 standalone, unverified
// versions, and evidence-conflict cases). Displays only trustworthy tool/command/
// cwd details, structured ask_question previews, or a multi-tool candidate list
// (never fabricating a single command when multiple calls are pending) and a
// single "Open terminal" button — never renders approve/deny/choice buttons or
// terminal key replay UI.
export function ReadonlyApprovalCard({
  agent,
  summary,
  asks,
  onOpenTerminal,
  fresh = false,
  inDialog = false,
}: ReadonlyApprovalCardProps) {
  const details = normalizeReadonlySummary(summary)
  const propAsks =
    !details.asks.length && Array.isArray(asks) && asks.length > 0
      ? normalizeReadonlySummary({ complete: false, asks }).asks
      : []
  const displayAsks = details.asks.length > 0 ? details.asks : propAsks
  const isAskQuestion =
    displayAsks.length > 0 ||
    (details.complete && (details.toolName === 'AskUserQuestion' || details.toolName === 'ask_question'))
  const hasMultiCandidates = !details.complete && details.candidates.length > 1
  const label = agentName(agent)
  const heading = t('approval.readonlyTitle', { agent: label })
  const desc = t('approval.readonlyDesc')
  const isZh = /[\u4e00-\u9fff]/.test(t('approval.readonlyIncomplete'))

  const multiNotice = isZh
    ? '本轮有多个待执行工具，请在下方内联终端核对当前高亮项'
    : 'Multiple tool calls are pending in this turn. Check the highlighted item in the terminal below.'
  const askGuide = isZh
    ? '请在下方内联终端一键选择，完成后本卡片将自动收起。'
    : 'Select an option in the terminal below; this card will collapse automatically once submitted.'

  const inner = (
    <>
      <div className="convo-ask-ro-head">
        <div className="convo-ask-q">{heading}</div>
        <p className="convo-ask-ro-desc">{desc}</p>
      </div>
      {isAskQuestion ? (
        <div className="convo-ask-ro-body convo-ask-ro-asks" data-readonly-kind="ask">
          {displayAsks.length > 0 ? (
            <ol className="convo-ask-ro-ask-list">
              {displayAsks.map((ask, idx) => (
                <li key={idx} className="convo-ask-ro-ask-item">
                  {ask.header && <div className="convo-ask-ro-ask-head">{ask.header}</div>}
                  <div className="convo-ask-ro-ask-q">{ask.question}</div>
                  {ask.options.length > 0 && (
                    <ul className="convo-ask-ro-ask-opts">
                      {ask.options.map((opt, oi) => (
                        <li key={oi} className="convo-ask-ro-ask-opt">
                          <span className="convo-ask-ro-ask-opt-label">{opt.label}</span>
                          {opt.description && (
                            <span className="convo-ask-ro-ask-opt-desc"> — {opt.description}</span>
                          )}
                        </li>
                      ))}
                    </ul>
                  )}
                </li>
              ))}
            </ol>
          ) : (
            <div className="convo-ask-ro-cmd-wrap">
              <pre className="convo-pre convo-ask-block convo-ask-ro-cmd">{details.command}</pre>
            </div>
          )}
          <p className="convo-ask-ro-desc convo-ask-ro-ask-guide">{askGuide}</p>
        </div>
      ) : details.complete ? (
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
      ) : hasMultiCandidates ? (
        <div className="convo-ask-ro-body convo-ask-ro-multi" role="note" data-readonly-kind="multi">
          <p className="convo-ask-ro-incomplete-text">{multiNotice}</p>
          <ol className="convo-ask-ro-cands">
            {details.candidates.map((cand, idx) => (
              <li key={idx} className="convo-ask-ro-cand">
                <code className="convo-ask-ro-code">{cand.toolName}</code>
                {cand.command && (
                  <>
                    <span className="convo-ask-ro-cand-sep" aria-hidden="true"> · </span>
                    <code className="convo-ask-ro-cand-cmd">{cand.command}</code>
                  </>
                )}
                {cand.cwd && (
                  <>
                    <span className="convo-ask-ro-cand-sep" aria-hidden="true"> · </span>
                    <code className="convo-ask-ro-path">{cand.cwd}</code>
                  </>
                )}
              </li>
            ))}
          </ol>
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
