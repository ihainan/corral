import { useCallback, useMemo, useState } from 'react'
import { ArrowLeft, ArrowRight, Check, X } from 'lucide-react'
import { errorText } from '../api'
import { t } from '../i18n'
import { readSessionsNow } from './agents'
import type { InboxDeliveryItem } from './inboxPolicy'
import { getInboxStoreSnapshot, refreshInboxState } from './inboxStore'
import { updateInboxDeliveries } from './inboxStoreActions'
import {
  areExpectedReturnItemsArchived,
  normalizeReturnDeliveryRecord,
  resolveInboxReturnBarAction,
  resolveVerifiedReturnItems,
} from './inboxViewLogic'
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
  recentDeliveries: readonly InboxDeliveryItem[]
  pendingTotal: number
  onReturnToInbox: () => void
  onCompleteAndReturn: (nextItemKey: string | null) => void
  onClose: () => void
  toast: (msg: string, err?: boolean) => void
}

export function InboxReturnBar({
  origin,
  isPhone,
  currentKey,
  currentAgentSession,
  pendingDeliveries,
  recentDeliveries,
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

  const returnState = useMemo(
    () =>
      resolveInboxReturnBarAction({
        origin,
        matchesCurrent,
        pendingDeliveries,
        recentDeliveries,
        pendingTotal,
      }),
    [origin, matchesCurrent, pendingDeliveries, recentDeliveries, pendingTotal],
  )

  const handleDoneAndNext = useCallback(() => {
    if (busy) return
    const verifiedItems = resolveVerifiedReturnItems(origin, matchesCurrent, pendingDeliveries)
    if (verifiedItems.length === 0) {
      if (areExpectedReturnItemsArchived(origin, matchesCurrent, recentDeliveries)) {
        onCompleteAndReturn(origin.nextItemKey)
        return
      }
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
            const latest = (res.deliveries ?? getInboxStoreSnapshot().deliveries).map(
              normalizeReturnDeliveryRecord,
            )
            if (areExpectedReturnItemsArchived(origin, matchesCurrent, latest)) {
              onCompleteAndReturn(origin.nextItemKey)
              return
            }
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
  }, [busy, origin, matchesCurrent, pendingDeliveries, recentDeliveries, onCompleteAndReturn, toast])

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
        {returnState.action === 'done_and_next' && (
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
        {returnState.action === 'next_item' && (
          <button
            type="button"
            className="btn btn-sm btn-primary wb-inbox-return-done"
            onClick={() => onCompleteAndReturn(origin.nextItemKey)}
          >
            <span>{isPhone ? t('inbox.nextPendingShort') : t('inbox.nextPending')}</span>
            <ArrowRight size={13} aria-hidden="true" />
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
