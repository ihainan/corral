import { t } from '../i18n'
import type { LlmConnectionSummary } from '../lib/llmProviders'
import { LlmProviderIcon } from './LlmProviderIcon'

export interface ConnectionSummaryProps {
  summary: LlmConnectionSummary
  hasKey: boolean
  keyHint?: string
  iconSize?: number
  className?: string
}

export function ConnectionSummary({
  summary,
  hasKey,
  keyHint,
  iconSize = 14,
  className,
}: ConnectionSummaryProps) {
  const showHost = Boolean(summary.host && !summary.isDefaultUrl)
  const keyText = hasKey
    ? keyHint
      ? t('llm.conn.keyStatusSetHint', { hint: keyHint })
      : t('llm.conn.keyStatusSet')
    : t('llm.conn.keyStatusUnset')

  return (
    <span className={'conn-summary' + (className ? ' ' + className : '')}>
      <span className="conn-summary-primary">
        <span className="conn-summary-provider">
          <LlmProviderIcon provider={summary.providerId} size={iconSize} />
          <span className="conn-summary-provider-name">{summary.providerName}</span>
        </span>
        {summary.model && <span className="conn-summary-model">{summary.model}</span>}
      </span>
      <span className="conn-summary-meta">
        {showHost && <span className="conn-summary-host">{summary.host}</span>}
        <span className="conn-summary-key">{keyText}</span>
      </span>
    </span>
  )
}
