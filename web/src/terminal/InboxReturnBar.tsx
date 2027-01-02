import { useCallback, useMemo, useState } from 'react'
import { ArrowLeft, Check, X } from 'lucide-react'
import { errorText } from '../api'
import { t } from '../i18n'
import { readSessionsNow } from './agents'
import type { InboxDeliveryItem } from './inboxPolicy'
import { refreshInboxState } from './inboxStore'
import { updateInboxDeliveries } from './inboxStoreActions'
import type { InboxReturnExpectedItem } from './InboxWorkspaceView'

export interface InboxReturnOrigin {
  targetKey: string
  agentSession: string
  expectedItems: InboxReturnExpectedItem[]
  nextItemKey: string | null
}

export interface InboxReturnBarProps {
  origin: InboxReturnOrigin
  isPhone: boolean
  currentKey: string | undefined
  currentAgentSession: string
  pendingDeliveries: readonly InboxDeliveryItem[]
  pendingTotal: number
  onReturnToInbox: () => void
  onCompleteAndReturn: (nextItemKey: string | null) => void
  onClose: () => void
  toast: (msg: string, err?: boolean) => void
}

function resolveVerifiedReturnItems(
  origin: InboxReturnOrigin,
  sessionMatches: boolean,
  pendingDeliveries: readonly InboxDeliveryItem[],
): { id: number; expected_version: number }[] {
  if (!sessionMatches || origin.expectedItems.length === 0) return []
  const pendingById = new Map<number, InboxDeliveryItem>()
  for (const d of pendingDeliveries) {
    if (!d.pinnedCompleted && d.state === 'pending' && d.id > 0) {
      pendingById.set(d.id, d)
    }
  }
  const verified: { id: number; expected_version: number }[] = []
  for (const exp of origin.expectedItems) {
    const live = pendingById.get(exp.id)
    if (!live) return []
    if (live.outcomeKind !== exp.outcomeKind) return []
    if (live.agentSession !== exp.agentSession) return []
    // Only tolerate a single unread->read (+1) version bump; reject reopen/other mutations.
    if (live.version !== exp.initialVersion) {
      if (!(exp.initialReadAt === 0 && live.readAt > 0 && live.version === exp.initialVersion + 1)) {
        return []
      }
    }
    verified.push({ id: live.id, expected_version: live.version })
  }
  return verified
}

export function InboxReturnBar({
  origin,
  isPhone,
  currentKey,
  currentAgentSession,
  pendingDeliveries,
  pendingTotal,
  onReturnToInbox,
  onCompleteAndReturn,
  onClose,
  toast,
}: InboxReturnBarProps) {
  const [busy, setBusy] = useState(false)

  const matchesCurrent = Boolean(
    currentKey === origin.targetKey &&
      (!origin.agentSession || !currentAgentSession || currentAgentSession === origin.agentSession),
  )

  const pendingItems = useMemo(
    () => resolveVerifiedReturnItems(origin, matchesCurrent, pendingDeliveries),
    [origin, matchesCurrent, pendingDeliveries],
  )

  const handleDoneAndNext = useCallback(() => {
    if (busy) return
    const verifiedItems = resolveVerifiedReturnItems(origin, matchesCurrent, pendingDeliveries)
    if (verifiedItems.length === 0) {
      toast(t('inbox.updateConflict'), true)
      void refreshInboxState()
      return
    }
    setBusy(true)
    void updateInboxDeliveries({
      action: 'mark_done',
      atomic: verifiedItems.length > 1,
      items: verifiedItems,
    })
      .then(
        (res) => {
          readSessionsNow()
          if (res.skipped_conflict.length > 0 && res.updated.length === 0) {
            toast(t('inbox.updateConflict'), true)
            void refreshInboxState()
            return
          }
          if (res.updated.length > 0) {
            toast(
              res.updated.length > 1
                ? t('inbox.markedGroupDoneToast', { n: res.updated.length })
                : t('inbox.markedDoneOne'),
            )
          }
          onCompleteAndReturn(origin.nextItemKey)
        },
        (err) => toast(errorText(err), true),
      )
      .finally(() => setBusy(false))
  }, [busy, origin, matchesCurrent, pendingDeliveries, onCompleteAndReturn, toast])

  return (
    <div className={'wb-inbox-return-bar' + (isPhone ? ' is-phone' : '')} role="region" aria-label={t('inbox.returnToInbox')}>
      <button type="button" className="wb-inbox-return-back" onClick={onReturnToInbox}>
        <ArrowLeft size={14} aria-hidden="true" />
        <span>
          {isPhone
            ? pendingTotal > 0
              ? t('inbox.returnToInboxShortN', { n: pendingTotal })
              : t('inbox.returnToInboxShort')
            : pendingTotal > 0
              ? t('inbox.returnToInboxRemaining', { n: pendingTotal })
              : t('inbox.returnToInbox')}
        </span>
      </button>
      <div className="wb-inbox-return-acts">
        {matchesCurrent && pendingItems.length > 0 && (
          <button
            type="button"
            className="btn btn-sm btn-primary wb-inbox-return-done"
            disabled={busy}
            onClick={handleDoneAndNext}
          >
            <Check size={13} aria-hidden="true" />
            <span>{isPhone ? t('inbox.doneAndNextShort') : t('inbox.doneAndNext')}</span>
          </button>
        )}
        <button
          type="button"
          className="icon-btn wb-inbox-return-close"
          aria-label={t('common.close')}
          title={t('common.close')}
          onClick={onClose}
        >
          <X size={14} aria-hidden="true" />
        </button>
      </div>
    </div>
  )
}
