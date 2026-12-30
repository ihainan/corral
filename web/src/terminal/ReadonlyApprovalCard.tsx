import { t } from '../i18n'
import { agentName } from './askText'
import {
  normalizeReadonlySummary,
  type ReadonlyApprovalAsk,
  type ReadonlyApprovalSummary,
} from './readonlyApprovalLogic'
import { formatToolApprovalView } from './structuredPermLogic'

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

  const structuredInput =
    details.complete && !isAskQuestion && details.toolInput
      ? details.cwd && !Object.prototype.hasOwnProperty.call(details.toolInput, 'cwd')
        ? { ...details.toolInput, cwd: details.cwd }
        : details.toolInput
      : null
  const structuredView =
    structuredInput && typeof formatToolApprovalView === 'function'
      ? formatToolApprovalView(details.toolName, structuredInput, (k) => t(k))
      : null
  const visibleStructuredFields = structuredView
    ? structuredView.fields.filter((f) => !(details.bypassSandbox && f.key === 'bypass_sandbox'))
    : []
  const hasStructuredToolBody = Boolean(structuredView || (details.complete && details.toolInputTruncated))
  const structuredDesc = structuredView?.description || details.description
  const structuredHasCwd = Boolean(visibleStructuredFields.some((f) => f.key === 'cwd'))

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
          {details.bypassSandbox && (
            <span className="convo-ask-bypass-badge" role="note" data-bypass-sandbox="true">
              {t('permHook.field.bypass_sandbox')}
            </span>
          )}
          <dl className="convo-ask-ro-meta">
            <div className="convo-ask-ro-row">
              <dt>{t('approval.readonlyTool')}</dt>
              <dd>
                <code className="convo-ask-ro-code">{details.toolName}</code>
              </dd>
            </div>
            {details.cwd && !structuredHasCwd && (
              <div className="convo-ask-ro-row">
                <dt>{t('approval.readonlyCwd')}</dt>
                <dd>
                  <code className="convo-ask-ro-path">{details.cwd}</code>
                </dd>
              </div>
            )}
          </dl>
          {hasStructuredToolBody ? (
            <div className="convo-ask-fields" data-readonly-structured="true">
              {structuredDesc && <p className="convo-ask-desc">{structuredDesc}</p>}
              {visibleStructuredFields.map((field, idx) => (
                <div key={idx} className="convo-ask-field">
                  <div className="convo-ask-field-head">
                    <span className={'convo-ask-field-label' + (field.isRawLabel ? ' is-raw' : '')}>{field.label}</span>
                  </div>
                  {field.collapsible ? (
                    <>
                      <div className="convo-ask-ro-preview">
                        {field.code ? (
                          <pre className="convo-pre convo-ask-block convo-ask-ro-cmd">{field.preview}</pre>
                        ) : (
                          <p className="convo-ask-desc">{field.preview}</p>
                        )}
                      </div>
                      <details className="convo-ask-ro-details">
                        <summary className="link-btn convo-ask-expand-btn convo-ask-ro-summary">
                          <span className="convo-ask-ro-summary-closed">{t('permHook.showFull', { n: field.totalChars })}</span>
                          <span className="convo-ask-ro-summary-open">{t('permHook.collapse')}</span>
                        </summary>
                        {field.code ? (
                          <pre className="convo-pre convo-ask-block convo-ask-ro-cmd is-expanded">{field.value}</pre>
                        ) : (
                          <p className="convo-ask-desc">{field.value}</p>
                        )}
                      </details>
                    </>
                  ) : field.code ? (
                    <pre className="convo-pre convo-ask-block convo-ask-ro-cmd">{field.value}</pre>
                  ) : (
                    <p className="convo-ask-desc">{field.value}</p>
                  )}
                </div>
              ))}
              {!structuredView && details.command && (
                <div className="convo-ask-ro-cmd-wrap">
                  <div className="convo-ask-ro-cmd-label">{t('approval.readonlyCommand')}</div>
                  <pre className="convo-pre convo-ask-block convo-ask-ro-cmd">{details.command}</pre>
                </div>
              )}
              {details.toolInputTruncated && (
                <p className="convo-ask-note" role="note" data-tool-input-truncated="true">
                  {t('convo.agyToolInputTruncated')}
                </p>
              )}
            </div>
          ) : (
            <>
              {details.description && <p className="convo-ask-desc">{details.description}</p>}
              {details.command && (
                <div className="convo-ask-ro-cmd-wrap">
                  <div className="convo-ask-ro-cmd-label">{t('approval.readonlyCommand')}</div>
                  <pre className="convo-pre convo-ask-block convo-ask-ro-cmd">{details.command}</pre>
                </div>
              )}
            </>
          )}
        </div>
      ) : hasMultiCandidates ? (
        <div className="convo-ask-ro-body convo-ask-ro-multi" role="note" data-readonly-kind="multi">
          <p className="convo-ask-ro-incomplete-text">{multiNotice}</p>
          <ol className="convo-ask-ro-cands">
            {details.candidates.map((cand, idx) => (
              <li key={idx} className="convo-ask-ro-cand">
                <code className="convo-ask-ro-code">{cand.toolName}</code>
                {cand.bypassSandbox && (
                  <>
                    <span className="convo-ask-ro-cand-sep" aria-hidden="true"> · </span>
                    <span className="convo-ask-bypass-badge" data-bypass-sandbox="true">
                      {t('permHook.field.bypass_sandbox')}
                    </span>
                  </>
                )}
                {cand.description && (
                  <>
                    <span className="convo-ask-ro-cand-sep" aria-hidden="true"> · </span>
                    <span className="convo-ask-ro-cand-desc">{cand.description}</span>
                  </>
                )}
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
