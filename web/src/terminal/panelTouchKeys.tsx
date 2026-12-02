import type { CSSProperties, ReactNode } from 'react'
import { ArrowDown, ArrowLeft, ArrowRight, ArrowUp } from 'lucide-react'
import { t } from '../i18n'

export type TouchKeyId = 'esc' | 'tab' | 'up' | 'down' | 'left' | 'right' | 'space' | 'enter'
export type TouchKeyGroup = 'left' | 'arrows' | 'right'

export interface TouchKeyDef {
  readonly id: TouchKeyId
  readonly label: string
  readonly seq: string
  readonly group: TouchKeyGroup
}

// Single-row layout order: Esc & Tab on the left, the four arrow keys grouped
// in the middle (rendered with icons), Space (wider) & Enter on the right.
export const TOUCH_KEYS: readonly TouchKeyDef[] = [
  { id: 'esc', label: 'Esc', seq: '\x1b', group: 'left' },
  { id: 'tab', label: 'Tab', seq: '\t', group: 'left' },
  { id: 'up', label: '↑', seq: '\x1b[A', group: 'arrows' },
  { id: 'down', label: '↓', seq: '\x1b[B', group: 'arrows' },
  { id: 'left', label: '←', seq: '\x1b[D', group: 'arrows' },
  { id: 'right', label: '→', seq: '\x1b[C', group: 'arrows' },
  { id: 'space', label: 'Space', seq: ' ', group: 'right' },
  { id: 'enter', label: 'Enter', seq: '\r', group: 'right' },
]

export const TOUCH_KEY_GROUPS: readonly { readonly id: TouchKeyGroup; readonly keys: readonly TouchKeyDef[] }[] = [
  { id: 'left', keys: TOUCH_KEYS.filter((k) => k.group === 'left') },
  { id: 'arrows', keys: TOUCH_KEYS.filter((k) => k.group === 'arrows') },
  { id: 'right', keys: TOUCH_KEYS.filter((k) => k.group === 'right') },
]

function keyFace(k: TouchKeyDef): ReactNode {
  switch (k.id) {
    case 'up':
      return <ArrowUp size={16} strokeWidth={2} aria-hidden="true" />
    case 'down':
      return <ArrowDown size={16} strokeWidth={2} aria-hidden="true" />
    case 'left':
      return <ArrowLeft size={16} strokeWidth={2} aria-hidden="true" />
    case 'right':
      return <ArrowRight size={16} strokeWidth={2} aria-hidden="true" />
    default:
      return k.label
  }
}

export function PanelTouchKeys({
  who,
  dark = true,
  chromeStyle,
  compact = false,
  onPress,
  status,
}: {
  who: string
  dark?: boolean
  chromeStyle?: CSSProperties
  compact?: boolean
  onPress: (id: TouchKeyId, seq: string) => void
  status?: ReactNode
}) {
  return (
    <div
      className={'convo-panelwin-keys term-vars ' + (dark ? 'dark' : 'light') + (compact ? ' is-compact' : '')}
      style={chromeStyle}
      role="toolbar"
      aria-label={t('term.keys')}
    >
      <div className="convo-panelwin-keyrow">
        {TOUCH_KEY_GROUPS.map((g) => (
          <div key={g.id} className={'convo-panelwin-keygrp' + (g.id === 'arrows' ? ' is-arrows' : '')} data-group={g.id}>
            {g.keys.map((k) => {
              const tip = t('panel.sendKey', { key: k.label, who })
              return (
                <button
                  key={k.id}
                  type="button"
                  className="convo-panelwin-key"
                  data-key={k.id}
                  onClick={() => onPress(k.id, k.seq)}
                  aria-label={tip}
                  title={tip}
                >
                  {keyFace(k)}
                </button>
              )
            })}
          </div>
        ))}
      </div>
      {status}
    </div>
  )
}
