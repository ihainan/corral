import type { ReactNode } from 'react'
import { MessageSquarePlus, Pencil } from 'lucide-react'
import { t } from '../i18n'
import type { ConvoHunk } from './conversation'
import {
  diffLineKindFromPrefix,
  diffLineNumber,
  reviewCommentLineId,
  type ReviewComment,
  type ReviewLineKind,
} from './reviewComments'

export interface HunkLineInfo {
  path: string
  kind: ReviewLineKind
  line: number
  code: string
  id: string
}

export interface HunksReviewProps {
  path: string
  compactTouch: boolean
  commentsById: ReadonlyMap<string, ReviewComment>
  selectedLineId: string | null
  editingLineId: string | null
  onSelectLine: (info: HunkLineInfo) => void
  onOpenEditor: (info: HunkLineInfo) => void
  renderLineExtra?: (info: HunkLineInfo, comment?: ReviewComment) => ReactNode
}

// An edit as Claude Code reported making it: its hunks with the lines'
// numbers (after the edit; before it, for a line removed), the lines left
// out between them said. (Also a file's diff as git reads it: the Changes
// view's; className: its look there.)
export function Hunks({
  hunks,
  cut,
  className = '',
  review,
}: {
  hunks: ConvoHunk[]
  cut?: boolean
  className?: string
  review?: HunksReviewProps
}) {
  const rows: ReactNode[] = []
  let end = 0 // (the new numbering just past the hunk before)
  hunks.forEach((h, hi) => {
    const hasLineNumbers = h.old_start > 0 || h.new_start > 0
    if (hi > 0 && hasLineNumbers && end > 0 && h.new_start > end) {
      rows.push(
        <div key={'g' + hi} className="convo-hunk-gap">
          {t('convo.unchanged', { n: h.new_start - end })}
        </div>,
      )
    } else if (hi > 0 && !hasLineNumbers) {
      rows.push(
        <div key={'g' + hi} className="convo-hunk-gap" aria-hidden="true">
          ···
        </div>,
      )
    }
    let o = h.old_start
    let n = h.new_start
    h.lines.forEach((l, li) => {
      const k = l[0] ?? ' '
      const kind = diffLineKindFromPrefix(k)
      const no = hasLineNumbers ? diffLineNumber(kind, o, n) : 0
      if (hasLineNumbers) {
        if (kind === 'del') o++
        else if (kind === 'add') n++
        else {
          o++
          n++
        }
      }
      const code = l.slice(1)
      if (!review) {
        rows.push(
          <div key={hi + '.' + li} className={'convo-hunk-line' + (k === '+' ? ' is-add' : k === '-' ? ' is-del' : '') + (hasLineNumbers ? '' : ' no-lineno')}>
            {hasLineNumbers && <span className="convo-hunk-no">{no}</span>}
            <span className="convo-hunk-sign">{k === ' ' ? '' : k === '-' ? '−' : '+'}</span>
            <span className="convo-hunk-text">{code}</span>
          </div>,
        )
        return
      }
      const id = reviewCommentLineId(review.path, kind, no)
      const info: HunkLineInfo = { path: review.path, kind, line: no, code, id }
      const comment = review.commentsById.get(id)
      const isSelected = review.selectedLineId === id
      const isEditing = review.editingLineId === id
      const rowKey = hi + '.' + li
      const gutterLabel = comment
        ? t('gch.review.editLineAria', { line: no })
        : t('gch.review.addLineAria', { line: no })
      const handleRowClick = review.compactTouch
        ? () => {
            const sel = typeof window !== 'undefined' ? window.getSelection()?.toString() : ''
            if (sel) return
            review.onSelectLine(info)
          }
        : undefined
      rows.push(
        <div key={rowKey} className="convo-hunk-wrap">
          <div
            className={
              'convo-hunk-line is-reviewable' +
              (k === '+' ? ' is-add' : k === '-' ? ' is-del' : '') +
              (comment ? ' has-comment' : '') +
              (isSelected || isEditing ? ' is-selected' : '')
            }
            onClick={handleRowClick}
          >
            <button
              type="button"
              className={'convo-hunk-no is-btn' + (comment ? ' has-comment' : '')}
              aria-label={gutterLabel}
              title={gutterLabel}
              onClick={(e) => {
                e.stopPropagation()
                if (review.compactTouch) review.onSelectLine(info)
                else review.onOpenEditor(info)
              }}
            >
              <span className="convo-hunk-no-num">{no}</span>
              <span className="convo-hunk-no-act" aria-hidden="true">
                {comment ? <Pencil size={11} /> : <MessageSquarePlus size={12} />}
              </span>
            </button>
            <span className="convo-hunk-sign">{k === ' ' ? '' : k === '-' ? '−' : '+'}</span>
            <span className="convo-hunk-text">{code}</span>
          </div>
          {review.renderLineExtra?.(info, comment)}
        </div>,
      )
    })
    end = hasLineNumbers ? n : 0
  })
  return (
    <div className={'convo-hunks ' + className}>
      {rows}
      {cut && <div className="convo-hunk-gap">{t('convo.patchCut')}</div>}
    </div>
  )
}
