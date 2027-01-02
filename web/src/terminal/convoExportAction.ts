import { getLang, t } from '../i18n'
import { saveFile } from '../saveFile'
import { exportMarkdown } from './convoExport'
import type { Item } from './convoItems'
import type { Convo } from './conversation'
import { formatPeerPlain, resolvePeerSender } from './peerSender'

export function exportConversationFile(opts: {
  title: string
  list: Item[]
  convo: Pick<Convo, 'older' | 'entries' | 'peers' | 'failing'>
  peerTitles?: ReadonlyMap<string, string>
  toast: (msg: string, bad?: boolean) => void
}): () => void {
  const { title, list, convo, peerTitles, toast } = opts
  const paren = (x: string) => (getLang() === 'zh-CN' ? '（' + x + '）' : '(' + x + ')')
  const fmtWhen = (ts?: string | number) => (ts ? new Date(ts).toLocaleString(getLang()) : '')
  return exportMarkdown(
    list,
    {
      title,
      exported: fmtWhen(Date.now()),
      from: convo.older ? fmtWhen(convo.entries[0]?.ts) || '?' : undefined,
      you: t('convoExport.you'),
      agent: t('convoExport.agent'),
      summary: t('convoExport.summary'),
      note: t('convoExport.note'),
      thinking: t('convoExport.thinking'),
      cut: t('convoExport.cut'),
      image: t('convoExport.image'),
      gone: t('convoExport.gone'),
      tool: (n, what, state) =>
        t('convoExport.tool', {
          name: n,
          what: what ? (getLang() === 'zh-CN' ? '：' : ': ') + what : '',
          state: t(state === 'running' ? 'convoExport.running' : state === 'failed' ? 'convoExport.failed' : 'convoExport.ok'),
        }),
      event: (p) => {
        const ev = p.event
        if (!ev) return ''
        if (ev.kind === 'peer') {
          const resolved = resolvePeerSender({
            from: ev.from,
            peerPid: ev.peer_pid,
            peerStart: ev.peer_start,
            peers: convo.peers,
            peerTitles,
            failing: convo.failing,
          })
          const head = formatPeerPlain(resolved, {
            from: (name) => t('convo.peerFrom', { name }),
            fromSession: (name) => t('convo.queuedFromName', { name }),
            notInCorral: t('convo.peerNotInCorral'),
          })
          return paren(head) + (ev.text ? ' ' + ev.text : '')
        }
        if (ev.kind === 'task')
          return (
            paren(
              t(`convo.task.${ev.task ?? 'cmd'}.${ev.status ?? 'done'}` as Parameters<typeof t>[0]) +
                (ev.code ? t('convo.task.code', { n: ev.code }) : ''),
            ) + (ev.text ? ' ' + ev.text : '')
          )
        const said = [ev.text, ev.goal, ev.why].filter(Boolean).join(' · ')
        return paren(t(('convoExport.ev.' + ev.kind) as Parameters<typeof t>[0])) + (said ? ' ' + said : '')
      },
      trouble: (p) => {
        const tr = p.trouble
        if (!tr) return ''
        return (
          paren(t(('convoExport.tr.' + tr.kind) as Parameters<typeof t>[0])) +
          [tr.name, tr.text]
            .filter(Boolean)
            .map((x) => ' ' + x)
            .join('')
        )
      },
      head: (tt, ex, from) =>
        `# ${tt}\n\n${t('convoExport.head', { at: ex })}${from ? t('convoExport.from', { from }) : t('convoExport.whole')}`,
    },
    (md) => {
      const fileName =
        (title.replace(/[\\/:*?"<>|\s]+/g, '-').slice(0, 60) || 'conversation') +
        '-' +
        new Date().toISOString().slice(0, 10) +
        '.md'
      void saveFile(fileName, md).then((saved) => {
        if (saved.how === 'saved') toast(t('file.saved', { name: saved.as }))
        else if (saved.how === 'started') toast(t('file.started', { name: fileName }))
        else if (saved.how === 'failed') toast(t('file.saveFailed'), true)
      })
    },
  )
}
