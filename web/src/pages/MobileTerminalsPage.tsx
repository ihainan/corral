import { useCallback, useEffect, useState } from 'react'
import { Plus, RefreshCw, SquareTerminal } from 'lucide-react'
import { api, errorText, type DiscoveredShell, type Host, type OpenChoice, type SessionInfo } from '../api'
import { useConnect } from '../connect'
import { t } from '../i18n'
import { navigate } from '../router'
import { useToast } from '../components/ui'
import { openAdHocTerminalDialog } from '../components/AdHocTerminalDialog'
import { sessionWhich } from '../terminal/sessionName'

export function MobileTerminalsPage() {
  const toast = useToast()
  const [sessions, setSessions] = useState<SessionInfo[] | null>(null)
  const [shells, setShells] = useState<DiscoveredShell[]>([])
  const [loading, setLoading] = useState(true)
  const [attachingKey, setAttachingKey] = useState<string | null>(null)

  const { connect, dialogs } = useConnect((s) => {
    navigate('/t/' + s.id)
  })

  const refresh = useCallback(async () => {
    setLoading(true)
    try {
      const [sessList, shellRes] = await Promise.all([
        api<SessionInfo[]>('GET', '/api/sessions', undefined, { timeoutMs: 15000 }).catch(() => [] as SessionInfo[]),
        api<{ shells: DiscoveredShell[] }>('GET', '/api/discovered-shells', undefined, { timeoutMs: 15000 }).catch(() => ({ shells: [] as DiscoveredShell[] })),
      ])
      setSessions(
        Array.isArray(sessList)
          ? sessList.filter((s) => !s.observed && !s.id.startsWith('obs_') && s.state !== 'exited')
          : [],
      )
      setShells(Array.isArray(shellRes?.shells) ? shellRes.shells : [])
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void refresh()
  }, [refresh])

  const attachShell = async (sh: DiscoveredShell) => {
    if (sh.attached_session_id) {
      navigate('/t/' + sh.attached_session_id)
      return
    }
    const key = `${sh.host_id}|${sh.mux_kind}|${sh.socket_path ?? ''}|${sh.session_id ?? sh.session_name}`
    setAttachingKey(key)
    try {
      const h = await api<Host>('GET', `/api/hosts/${sh.host_id}`)
      const open: OpenChoice =
        sh.mux_kind === 'herdr'
          ? { kind: 'herdr', name: sh.session_name === 'default' ? '' : sh.session_name }
          : {
              kind: 'tmux',
              name: sh.session_name,
              ...(sh.session_id ? { session_id: sh.session_id } : {}),
              ...(sh.socket_path ? { tmux_socket: sh.socket_path } : {}),
            }
      connect(h, open)
    } catch (e) {
      toast(errorText(e), true)
    } finally {
      setAttachingKey((cur) => (cur === key ? null : cur))
    }
  }

  const activeList = sessions ?? []

  return (
    <main className="page mobile-terminals-page">
      <header className="page-head">
        <div className="page-head-main">
          <h1>{t('nav.terminals')}</h1>
        </div>
        <div className="page-head-acts">
          <button
            type="button"
            className="icon-btn"
            onClick={() => void refresh()}
            aria-label={t('preview.reload')}
            title={t('preview.reload')}
          >
            <RefreshCw size={16} strokeWidth={1.75} aria-hidden="true" />
          </button>
          <button type="button" className="btn btn-primary" onClick={openAdHocTerminalDialog}>
            <Plus size={15} strokeWidth={2} aria-hidden="true" />
            <span>{t('mobileTerm.adhocShort')}</span>
          </button>
        </div>
      </header>

      <section className="mobile-term-sec" aria-label={t('mobileTerm.activeTitle')}>
        <h2 className="mobile-term-sec-head">{t('mobileTerm.activeTitle')}</h2>
        {loading && sessions === null ? (
          <p className="hint">{t('common.loading')}</p>
        ) : activeList.length === 0 ? (
          <p className="hint">{t('mobileTerm.noActive')}</p>
        ) : (
          <div className="mobile-term-list" role="list">
            {activeList.map((s) => (
              <button
                key={s.id}
                type="button"
                role="listitem"
                className="mobile-term-row"
                onClick={() => navigate('/t/' + s.id)}
              >
                <SquareTerminal size={17} strokeWidth={1.75} aria-hidden="true" />
                <span className="mobile-term-row-main">
                  <span className="mobile-term-row-title">{s.display_name || s.host_name || s.id}</span>
                  <span className="mobile-term-row-sub">
                    {s.host_name ? `${s.host_name} · ${sessionWhich(s, activeList)}` : sessionWhich(s, activeList)}
                  </span>
                </span>
                <span className="mobile-term-badge">{s.persistence || 'ssh'}</span>
              </button>
            ))}
          </div>
        )}
      </section>

      <section className="mobile-term-sec" aria-label={t('mobileTerm.discoveredTitle')}>
        <h2 className="mobile-term-sec-head">{t('mobileTerm.discoveredTitle')}</h2>
        {shells.length === 0 ? (
          <p className="hint">{t('mobileTerm.noDiscovered')}</p>
        ) : (
          <div className="mobile-term-list" role="list">
            {shells.map((sh) => {
              const key = `${sh.host_id}|${sh.mux_kind}|${sh.socket_path ?? ''}|${sh.session_id ?? sh.session_name}`
              const busy = attachingKey === key
              return (
                <button
                  key={key}
                  type="button"
                  role="listitem"
                  className="mobile-term-row"
                  disabled={busy}
                  onClick={() => void attachShell(sh)}
                >
                  <SquareTerminal size={17} strokeWidth={1.75} aria-hidden="true" />
                  <span className="mobile-term-row-main">
                    <span className="mobile-term-row-title">{sh.session_name || sh.mux_kind}</span>
                    <span className="mobile-term-row-sub">
                      {sh.host_name}
                      {sh.panes ? ` · ${t('mobileTerm.paneCount', { n: sh.panes })}` : ''}
                    </span>
                  </span>
                  <span className="mobile-term-badge">{busy ? t('common.loading') : sh.mux_kind}</span>
                </button>
              )
            })}
          </div>
        )}
      </section>

      <section className="mobile-term-sec">
        <button type="button" className="btn mobile-term-adhoc-btn" onClick={openAdHocTerminalDialog}>
          <SquareTerminal size={16} strokeWidth={1.75} aria-hidden="true" />
          <span>{t('host.adhocTitle')}</span>
        </button>
      </section>

      {dialogs}
    </main>
  )
}
