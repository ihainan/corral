import { useCallback, useState, type ReactNode } from 'react'
import { ChevronRight, FolderOpen, GitCompareArrows, Info, Layers } from 'lucide-react'
import { Dialog, DialogHead } from '../components/ui'
import { t } from '../i18n'
import { CardBody, type CardActs, type CardData, type CardGitSummary } from './sessionCard'

export interface MobileWorkspaceSheetProps {
  data: CardData
  acts: CardActs
  quota?: ReactNode
  changedCount?: number
  onOpenChanges: () => void
  onOpenFiles?: () => void
  onOpenSubscriptions?: () => void
  onGitInfo?: (info: CardGitSummary) => void
  onClose: () => void
  returnFocus?: () => HTMLElement | null
}

// Mobile bottom sheet unifying the desktop right Dock's 3 workspaces
// (Changes, Files, Info & Quota) behind a single header trigger.
// Opens directly to Info & Quota with the 5h/weekly quota summary above the fold;
// tapping Changes or Files closes the sheet cleanly before opening the target dialog
// so mobile never stacks double modal backdrops.
export function MobileWorkspaceSheet({
  data,
  acts,
  quota,
  changedCount = 0,
  onOpenChanges,
  onOpenFiles,
  onOpenSubscriptions,
  onGitInfo,
  onClose,
  returnFocus,
}: MobileWorkspaceSheetProps) {
  const [liveChangedCount, setLiveChangedCount] = useState<number | null>(null)
  const effectiveChangedCount = liveChangedCount ?? changedCount

  const handleGitInfo = useCallback(
    (info: CardGitSummary) => {
      if (info.repo && info.status) {
        setLiveChangedCount(info.changed + info.untracked)
      } else {
        setLiveChangedCount(0)
      }
      onGitInfo?.(info)
    },
    [onGitInfo],
  )

  return (
    <Dialog
      sheet
      title={t('mobileWb.title')}
      onClose={onClose}
      hideTitle
      className="dlg scard-dialog mobile-wb-sheet"
      returnFocus={returnFocus}
    >
      <DialogHead icon={<Layers size={16} />} title={t('mobileWb.title')} onClose={onClose} />
      <div className="mobile-wb-tabs" role="tablist" aria-label={t('mobileWb.title')}>
        <button
          type="button"
          role="tab"
          aria-selected={false}
          data-wb-tab="changes"
          className="mobile-wb-tab"
          onClick={() => {
            onClose()
            onOpenChanges()
          }}
        >
          <GitCompareArrows size={14} aria-hidden="true" />
          <span>{t('mobileWb.tabChanges')}</span>
          {effectiveChangedCount > 0 && (
            <span className="mobile-wb-tab-badge">
              {effectiveChangedCount > 99 ? '99+' : effectiveChangedCount}
            </span>
          )}
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={false}
          data-wb-tab="files"
          className="mobile-wb-tab"
          disabled={!onOpenFiles}
          onClick={() => {
            if (!onOpenFiles) return
            onClose()
            onOpenFiles()
          }}
        >
          <FolderOpen size={14} aria-hidden="true" />
          <span>{t('mobileWb.tabFiles')}</span>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={true}
          data-wb-tab="info"
          className="mobile-wb-tab is-on"
        >
          <Info size={14} aria-hidden="true" />
          <span>{t('mobileWb.tabInfo')}</span>
        </button>
      </div>
      <div className="dlg-body scard mobile-wb-body" role="tabpanel" aria-label={t('mobileWb.tabInfo')}>
        {(quota || onOpenSubscriptions) && (
          <section className="scard-sec mobile-wb-quota-top" aria-label={t('quota.title')}>
            {quota && <div className="scard-quota mobile-wb-quota-slot">{quota}</div>}
            {onOpenSubscriptions && (
              <button
                type="button"
                className="mobile-wb-subs-link"
                onClick={() => {
                  onClose()
                  onOpenSubscriptions()
                }}
              >
                <span>{t('mobileWb.allSubscriptions')}</span>
                <ChevronRight size={14} aria-hidden="true" />
              </button>
            )}
          </section>
        )}
        <CardBody data={data} acts={acts} close={onClose} onGitInfo={handleGitInfo} />
      </div>
    </Dialog>
  )
}
