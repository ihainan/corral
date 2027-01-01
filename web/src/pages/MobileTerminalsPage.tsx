import { useCallback, useEffect, useState } from 'react'
import { ChevronRight, Plus, RefreshCw, Server, SquareTerminal } from 'lucide-react'
import { api, errorText, type DiscoveredShell, type Host, type OpenChoice, type SessionInfo } from '../api'
import { useConnect } from '../connect'
import { t } from '../i18n'
import { navigate } from '../router'
import { LoadError, Menu, useToast } from '../components/ui'
import { AppLink } from '../components/AppLink'
import { filterUnattachedDiscoveredShells, mobileTerminalActiveRowLabels } from '../terminal/sessionName'

export function MobileTerminalsPage() {
  const toast = useToast()
  const [sessions, setSessions] = useState<SessionInfo[] | null>(null)
  const [shells, setShells] = useState<DiscoveredShell[]>([])
  const [hosts, setHosts] = useState<Host[] | null>(null)
  const [hostsFailed, setHostsFailed] = useState(false)
  const [loading, setLoading] = useState(true)
  const [attachingKey, setAttachingKey] = useState<string | null>(null)

  const { connect, busyHost, dialogs } = useConnect((s) => {
    navigate('/t/' + s.id)
  })

  const refresh = useCallback(async () => {
    setLoading(true)
    try {
      const [sessRes, shellRes, hostRes] = await Promise.allSettled([
        api<SessionInfo[]>('GET', '/api/sessions', undefined, { timeoutMs: 15000 }),
        api<{ shells: DiscoveredShell[] }>('GET', '/api/discovered-shells', undefined, { timeoutMs: 15000 }),
        api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000 }),
      ])
      if (sessRes.status === 'fulfilled') {
        setSessions(
          Array.isArray(sessRes.value)
            ? sessRes.value.filter((s) => !s.observed && !s.id.startsWith('obs_') && s.state !== 'exited')
            : [],
        )
      } else {
        setSessions((prev) => prev ?? [])
      }
      if (shellRes.status === 'fulfilled') {
        setShells(Array.isArray(shellRes.value?.shells) ? shellRes.value.shells : [])
      }
      if (hostRes.status === 'fulfilled' && Array.isArray(hostRes.value)) {
        setHosts(hostRes.value)
        setHostsFailed(false)
      } else {
        setHostsFailed(true)
      }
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
  const discoveredList = filterUnattachedDiscoveredShells(shells, activeList)
  const hostList = hosts ?? []

  return (
    <main className="page mobile-terminals-page">
      <header className="page-head mobile-term-head">
        <div className="page-head-main mobile-term-head-main">
          <h1>{t('nav.terminals')}</h1>
        </div>
        <div className="page-head-acts mobile-term-head-acts">
          <button
            type="button"
            className="icon-btn"
            onClick={() => void refresh()}
            aria-label={t('preview.reload')}
            title={t('preview.reload')}
          >
            <RefreshCw size={16} strokeWidth={1.75} aria-hidden="true" />
          </button>
          {hosts !== null && hostList.length === 1 ? (
            <button
              type="button"
              className="btn mobile-term-new-btn"
              disabled={busyHost === hostList[0].id}
              onClick={() => connect(hostList[0])}
            >
              <Plus size={15} strokeWidth={2} aria-hidden="true" />
              <span>{t('hosts.newSession')}</span>
            </button>
          ) : hosts !== null && hostList.length > 1 ? (
            <Menu
              label={t('hosts.newSession')}
              heading={t('hosts.newSession')}
              items={() =>
                hostList.map((h) => ({
                  label: h.name,
                  hint: `${h.username}@${h.address}${h.port !== 22 ? ':' + h.port : ''}`,
                  icon: <Server size={16} />,
                  onSelect: () => connect(h),
                }))
              }
              button={(open, toggle) => (
                <button
                  type="button"
                  className="btn mobile-term-new-btn"
                  aria-expanded={open}
                  aria-haspopup="menu"
                  onClick={toggle}
                >
                  <Plus size={15} strokeWidth={2} aria-hidden="true" />
                  <span>{t('hosts.newSession')}</span>
                </button>
              )}
            />
          ) : hosts !== null && !hostsFailed ? (
            <AppLink className="btn mobile-term-new-btn" href="/hosts/new">
              <Plus size={15} strokeWidth={2} aria-hidden="true" />
              <span>{t('hosts.add')}</span>
            </AppLink>
          ) : null}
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
            {activeList.map((s) => {
              const { title: rowTitle, subtitle: rowSub } = mobileTerminalActiveRowLabels(s, activeList)
              return (
                <button
                  key={s.id}
                  type="button"
                  role="listitem"
                  className="mobile-term-row"
                  onClick={() => navigate('/t/' + s.id)}
                >
                  <span className="mobile-term-ic" aria-hidden="true">
                    <SquareTerminal size={16} strokeWidth={1.75} />
                  </span>
                  <span className="mobile-term-row-main">
                    <span className="mobile-term-row-title">{rowTitle}</span>
                    <span className="mobile-term-row-sub">{rowSub}</span>
                  </span>
                  <span className="mobile-term-trail">
                    <span className="mobile-term-badge">{s.persistence || 'ssh'}</span>
                    <span className="mobile-term-cue" aria-hidden="true">
                      {t('hosts.open')}
                      <ChevronRight size={14} strokeWidth={1.75} />
                    </span>
                  </span>
                </button>
              )
            })}
          </div>
        )}
      </section>

      <section className="mobile-term-sec" aria-label={t('mobileTerm.discoveredTitle')}>
        <h2 className="mobile-term-sec-head">{t('mobileTerm.discoveredTitle')}</h2>
        {discoveredList.length === 0 ? (
          <p className="hint">{t('mobileTerm.noDiscovered')}</p>
        ) : (
          <div className="mobile-term-list" role="list">
            {discoveredList.map((sh) => {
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
                  <span className="mobile-term-ic" aria-hidden="true">
                    <SquareTerminal size={16} strokeWidth={1.75} />
                  </span>
                  <span className="mobile-term-row-main">
                    <span className="mobile-term-row-title">{sh.session_name || sh.mux_kind}</span>
                    <span className="mobile-term-row-sub">
                      {sh.host_name}
                      {sh.panes ? ` · ${t('mobileTerm.paneCount', { n: sh.panes })}` : ''}
                    </span>
                  </span>
                  <span className="mobile-term-trail">
                    <span className="mobile-term-badge">{sh.mux_kind}</span>
                    <span className="mobile-term-cue" aria-hidden="true">
                      {busy ? t('common.loading') : t('hosts.connect')}
                      <ChevronRight size={14} strokeWidth={1.75} />
                    </span>
                  </span>
                </button>
              )
            })}
          </div>
        )}
      </section>

      {(hostsFailed || hostList.length > 0) && (
        <section className="mobile-term-sec" aria-label={t('hosts.title')}>
          <h2 className="mobile-term-sec-head">{t('hosts.title')}</h2>
          {hostsFailed && <LoadError text={t('hosts.loadFailed')} onRetry={() => void refresh()} />}
          {hostList.length > 0 && (
            <div className="mobile-term-list" role="list">
              {hostList.map((h) => (
                <button
                  key={h.id}
                  type="button"
                  role="listitem"
                  className="mobile-term-row"
                  disabled={busyHost === h.id}
                  onClick={() => connect(h)}
                >
                  <span className="mobile-term-ic" aria-hidden="true">
                    <Server size={16} strokeWidth={1.75} />
                  </span>
                  <span className="mobile-term-row-main">
                    <span className="mobile-term-row-title">{h.name}</span>
                    <span className="mobile-term-row-sub mono">
                      {h.username}@{h.address}
                      {h.port !== 22 ? `:${h.port}` : ''}
                    </span>
                  </span>
                  <span className="mobile-term-trail">
                    <span className="mobile-term-cue" aria-hidden="true">
                      {busyHost === h.id ? t('hosts.connecting') : t('hosts.connect')}
                      <ChevronRight size={14} strokeWidth={1.75} />
                    </span>
                  </span>
                </button>
              ))}
            </div>
          )}
        </section>
      )}

      {dialogs}
    </main>
  )
}
