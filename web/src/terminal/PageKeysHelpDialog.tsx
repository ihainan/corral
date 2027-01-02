import { Fragment } from 'react'
import { Keyboard } from 'lucide-react'
import { Dialog, DialogHead } from '../components/ui'
import { t, type I18nKey } from '../i18n'
import { PALETTE_CMD_KEY, PALETTE_KEY } from '../palette'
import { useWorkbench } from '../workbench'
import { NEW_AGENT_KEY } from './newAgentPolicy'
import {
  CHANGES_PANEL_KEY,
  FILES_PANEL_KEY,
  FIND_IN_CONVO_KEY,
  MODEL_PICK_KEY,
  onMac,
  RAIL_KEYS,
  SPLIT_TOGGLE_KEY,
  SUBS_OPEN_KEY,
  TAB_NEXT_KEY,
  TAB_PREV_KEY,
  TERM_VIEW_KEY,
} from './pageKeys'

const mac = onMac()
const KEY_SIDE = mac ? '⌘B' : 'Ctrl+B'
const keySearch = () => (mac ? '⌘P' : 'Ctrl+P')

export function PageKeysHelpDialog({ onClose, side }: { onClose: () => void; side: boolean }) {
  const wb = useWorkbench()
  type Row = [string[], I18nKey]
  const groups: [I18nKey, Row[]][] = [
    ...(side
      ? ([
          [
            'pageKeys.gAgents',
            [
              [mac ? ['⌥↑', '⌥↓'] : ['Alt+↑', 'Alt+↓'], 'pageKeys.switch'],
              [[keySearch()], 'pageKeys.search'],
              [[KEY_SIDE], 'pageKeys.side'],
              [[NEW_AGENT_KEY], 'pageKeys.newAgent'],
              [[TAB_PREV_KEY, TAB_NEXT_KEY], 'pageKeys.tabStep'],
              [[SPLIT_TOGGLE_KEY], 'pageKeys.splitToggle'],
              ...(wb
                ? ([
                    [[RAIL_KEYS], 'pageKeys.rail'],
                    [[TERM_VIEW_KEY], 'pageKeys.termView'],
                    [[PALETTE_KEY], 'settings.general.scPalette'],
                    [[PALETTE_CMD_KEY], 'pageKeys.paletteCmd'],
                    [[SUBS_OPEN_KEY], 'pageKeys.subs'],
                  ] as Row[])
                : []),
            ],
          ],
        ] as [I18nKey, Row[]][])
      : []),
    [
      'pageKeys.gConvo',
      [
        [[FIND_IN_CONVO_KEY], 'pageKeys.findConvo'],
        [[FILES_PANEL_KEY], 'pageKeys.filesPanel'],
        [[CHANGES_PANEL_KEY], 'pageKeys.changesPanel'],
        [[MODEL_PICK_KEY], 'pageKeys.modelPick'],
        [['[', ']'], 'pageKeys.jump'],
        ...(mac ? ([[['Ctrl+O'], 'pageKeys.fold']] as Row[]) : []),
        [['?'], 'pageKeys.help'],
      ],
    ],
    [
      'pageKeys.gInput',
      [
        [mac ? ['Return', '⌘Return'] : ['Enter', 'Ctrl+Enter'], 'pageKeys.send'],
        [['Shift+' + (mac ? 'Return' : 'Enter')], 'pageKeys.newline'],
        [mac ? ['⌘Return', 'Shift+⌘Return'] : ['Ctrl+Enter', 'Ctrl+Shift+Enter'], 'pageKeys.sendNow'],
        [['↑', '↓'], 'pageKeys.history'],
        [['Tab'], 'pageKeys.suggestion'],
        [['Esc'], 'pageKeys.stop'],
      ],
    ],
    ['pageKeys.gCard', [[['1–9', 'Esc'], 'pageKeys.card']]],
    [
      'pageKeys.gTerminal',
      [
        [[mac ? '⌘C' : 'Ctrl+Shift+C'], 'pageKeys.termCopy'],
        [[mac ? '⌘V' : 'Ctrl+Shift+V'], 'pageKeys.termPaste'],
        [[mac ? '⇧⌘Return' : 'Ctrl+Shift+Enter'], 'pageKeys.termComposer'],
      ],
    ],
  ]
  return (
    <Dialog title={t('pageKeys.title')} onClose={onClose} hideTitle className="dlg page-keys-dialog">
      <DialogHead icon={<Keyboard size={16} />} title={t('pageKeys.title')} onClose={onClose} />
      <div className="dlg-body">
        {groups.map(([g, rows]) => (
          <section key={g} className="page-keys-group">
            <h3 className="page-keys-head">{t(g)}</h3>
            <dl className="page-keys">
              {rows.map(([k, what]) => (
                <div key={what} className="page-keys-row">
                  <dt>{t(what)}</dt>
                  <dd>
                    {k.map((x, i) => (
                      <Fragment key={x}>
                        {i > 0 && <span className="page-keys-or">/</span>}
                        <kbd>{x}</kbd>
                      </Fragment>
                    ))}
                  </dd>
                </div>
              ))}
            </dl>
          </section>
        ))}
        <p className="page-keys-note">{t(mac ? 'pageKeys.noteMac' : 'pageKeys.note')}</p>
      </div>
    </Dialog>
  )
}
