import { useId, useState, type ReactNode } from 'react'
import { ChevronRight, Info } from 'lucide-react'
import { t } from '../i18n'

/**
 * Click-to-open inline info disclosure button + collapsible note.
 * Works identically on desktop (click) and touch screens (>=44px hit target),
 * and never clips inside overflow: hidden cards.
 */
export function InfoTipButton(props: {
  open: boolean
  onToggle: () => void
  panelId: string
  label?: string
}) {
  const ariaLabel = props.label ? `${t('settings.infoMore')}: ${props.label}` : t('settings.infoMore')
  return (
    <button
      type="button"
      className={'icon-btn info-tip-btn' + (props.open ? ' is-open' : '')}
      aria-expanded={props.open}
      aria-controls={props.open ? props.panelId : undefined}
      aria-label={ariaLabel}
      title={t('settings.infoMore')}
      onClick={(e) => {
        e.preventDefault()
        e.stopPropagation()
        props.onToggle()
      }}
    >
      <Info size={14} strokeWidth={1.75} aria-hidden="true" />
    </button>
  )
}

export function InfoTip(props: { label?: string; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  const panelId = useId()
  return (
    <span className="info-tip">
      <InfoTipButton open={open} onToggle={() => setOpen((v) => !v)} panelId={panelId} label={props.label} />
      {open && (
        <span id={panelId} className="info-tip-body" role="note">
          {props.children}
        </span>
      )}
    </span>
  )
}

export function Setting(props: {
  label: string
  hint?: ReactNode
  info?: ReactNode
  icon?: ReactNode
  id?: string
  itemId?: string
  wide?: boolean
  stack?: boolean
  className?: string
  children: ReactNode
}) {
  const [infoOpen, setInfoOpen] = useState(false)
  const panelId = useId()
  const cls =
    'setting' +
    (props.wide ? ' setting-wide' : '') +
    (props.stack ? ' setting-stack' : '') +
    (props.className ? ' ' + props.className : '')
  return (
    <div className={cls} data-setting-item={props.itemId}>
      <div className="setting-head">
        {props.icon && (
          <span className="setting-row-ic" aria-hidden="true">
            {props.icon}
          </span>
        )}
        <div className="setting-label">
          <span className="setting-title-line">
            <span id={props.id}>{props.label}</span>
            {props.info && (
              <InfoTipButton
                open={infoOpen}
                onToggle={() => setInfoOpen((v) => !v)}
                panelId={panelId}
                label={props.label}
              />
            )}
          </span>
          {props.hint && <span className="hint">{props.hint}</span>}
          {props.info && infoOpen && (
            <span id={panelId} className="info-tip-body" role="note">
              {props.info}
            </span>
          )}
        </div>
      </div>
      <div className="setting-control">{props.children}</div>
    </div>
  )
}

export function Switch(props: {
  label: string
  checked: boolean
  onChange: (v: boolean) => void
  hint?: ReactNode
  info?: ReactNode
  icon?: ReactNode
  disabled?: boolean
  itemId?: string
}) {
  const inputId = useId()
  const panelId = useId()
  const [infoOpen, setInfoOpen] = useState(false)
  return (
    <div className={'setting setting-switch-row' + (props.disabled ? ' is-disabled' : '')} data-setting-item={props.itemId}>
      <div className="setting-head">
        {props.icon && (
          <span className="setting-row-ic" aria-hidden="true">
            {props.icon}
          </span>
        )}
        <div className="setting-label">
          <span className="setting-title-line">
            <label htmlFor={inputId} className="setting-switch-label">{props.label}</label>
            {props.info && (
              <InfoTipButton
                open={infoOpen}
                onToggle={() => setInfoOpen((v) => !v)}
                panelId={panelId}
                label={props.label}
              />
            )}
          </span>
          {props.hint && <span className="hint">{props.hint}</span>}
          {props.info && infoOpen && (
            <span id={panelId} className="info-tip-body" role="note">
              {props.info}
            </span>
          )}
        </div>
      </div>
      <div className="setting-control">
        <input
          id={inputId}
          type="checkbox"
          role="switch"
          className="switch"
          checked={props.checked}
          disabled={props.disabled}
          onChange={(e) => props.onChange(e.target.checked)}
        />
      </div>
    </div>
  )
}

export function Seg<T extends string>(props: {
  labelledBy: string
  value: T
  options: [T, string][]
  onChange: (v: T) => void
  className?: string
}) {
  return (
    <div className={'seg' + (props.className ? ' ' + props.className : '')} role="group" aria-labelledby={props.labelledBy}>
      {props.options.map(([v, label]) => (
        <button key={v} type="button" aria-pressed={props.value === v} onClick={() => props.onChange(v)}>
          {label}
        </button>
      ))}
    </div>
  )
}

export function SettingNavRow(props: {
  label: string
  hint?: ReactNode
  summary?: ReactNode
  icon?: ReactNode
  itemId?: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      className="setting setting-link setting-nav-row"
      data-setting-item={props.itemId}
      onClick={props.onClick}
    >
      {props.icon && (
        <span className="setting-row-ic" aria-hidden="true">
          {props.icon}
        </span>
      )}
      <span className="setting-label">
        <span>{props.label}</span>
        {props.hint && <span className="hint">{props.hint}</span>}
      </span>
      {props.summary && <span className="setting-nav-summary">{props.summary}</span>}
      <ChevronRight size={15} className="chev" aria-hidden="true" />
    </button>
  )
}
