import { useCallback, useEffect, useRef, useState, type DragEvent, type FormEvent } from 'react'
import { Check, ChevronRight, Copy, Eye, EyeOff, FileUp, Import, KeyRound, MoreHorizontal, Plus, Search, Trash2, TriangleAlert, Upload, X } from 'lucide-react'
import { api, ApiError, authGen, errorText, onAuthChange, type Host, type KeyCred } from '../api'
import { bindLoadRetryBrowserEvents, createLoadRetryController, type LoadRetryController } from '../loadRetry'
import { formatDateTime, joinLabel, relTime, t } from '../i18n'
import { navigate } from '../router'
import { Confirm, CopyButton, Dialog, EmptyState, Field, LoadError, Menu, MenuLayer, copyText, useMedia, useToast } from '../components/ui'
import { HostKeyConfirmBody } from '../components/HostKeyDialog'
import { AppLink } from '../components/AppLink'
import { buildDeleteKeyConfirm, checkText, resolveInUseHosts, snapshotMatchesInUseNames, type HostCheck } from './pageText'
import { consumePendingPaletteAction, PALETTE_ACTION_EVENT, type PaletteAction } from '../paletteLogic'
import { deskRowKey, useDeskPages } from '../workbench'

// "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5…Jk0q4"
function shortKey(k: string) {
  const [type, body] = k.split(' ')
  if (!body || body.length < 24) return k
  return `${type} ${body.slice(0, 16)}…${body.slice(-6)}`
}

export function KeysPage({
  embedded = false,
  searchQuery,
  actionTrigger,
  onActionConsumed,
  onCountChange,
}: {
  embedded?: boolean
  searchQuery?: string
  actionTrigger?: { kind: 'generate' | 'import'; seq: number } | null
  onActionConsumed?: () => void
  onCountChange?: (count: number) => void
} = {}) {
  const toast = useToast()
  const desk = useDeskPages()
  const overlayInspector = useMedia('(max-width: 1119.98px)')
  const [keys, setKeys] = useState<KeyCred[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [hosts, setHosts] = useState<Host[] | null>(null)
  const [hostsFailed, setHostsFailed] = useState(false)
  const [open, setOpen] = useState<number | null>(null)
  const [dialog, setDialog] = useState<React.ReactNode>(null)
  const [ctxMenu, setCtxMenu] = useState<{ key: KeyCred; anchor: DOMRect; trigger: HTMLElement | null } | null>(null)
  const [localQ, setLocalQ] = useState('')
  const pageEl = useRef<HTMLElement>(null)
  const inspectorCloseRef = useRef<HTMLButtonElement>(null)
  const focusInspectorOnOpenRef = useRef(false)

  const keysRef = useRef<KeyCred[] | null>(null)
  keysRef.current = keys
  const hostsRef = useRef<Host[] | null>(null)
  hostsRef.current = hosts
  const keysCtlRef = useRef<LoadRetryController | null>(null)
  const hostsCtlRef = useRef<LoadRetryController | null>(null)
  const onCountChangeRef = useRef(onCountChange)
  onCountChangeRef.current = onCountChange

  const load = useCallback(() => {
    keysCtlRef.current?.trigger({ force: true, queueIfInFlight: true })
    hostsCtlRef.current?.trigger({ force: true, queueIfInFlight: true })
  }, [])
  const retryKeys = useCallback(() => {
    keysCtlRef.current?.retryNow()
  }, [])
  const retryHosts = useCallback(() => {
    hostsCtlRef.current?.retryNow()
  }, [])

  useEffect(() => {
    const keysCtl = createLoadRetryController<KeyCred[]>({
      load: (signal) => api<KeyCred[]>('GET', '/api/credentials', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => keysRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (k) => {
        if (!Array.isArray(k)) throw new Error('invalid keys payload')
        keysRef.current = k
        setKeys(k)
        setFailed(false)
        onCountChangeRef.current?.(k.length)
      },
      onError: () => {
        setFailed(true)
      },
    })
    const hostsCtl = createLoadRetryController<Host[]>({
      load: (signal) => api<Host[]>('GET', '/api/hosts', undefined, { timeoutMs: 15000, signal, noEarlyRetry: true }),
      hasData: () => hostsRef.current !== null,
      isHidden: () => document.hidden,
      getAuthGen: authGen,
      onSuccess: (h) => {
        if (!Array.isArray(h)) throw new Error('invalid hosts payload')
        hostsRef.current = h
        setHosts(h)
        setHostsFailed(false)
      },
      onError: () => {
        setHostsFailed(true)
      },
    })
    keysCtlRef.current = keysCtl
    hostsCtlRef.current = hostsCtl
    const unbindKeys = bindLoadRetryBrowserEvents(keysCtl, onAuthChange)
    const unbindHosts = bindLoadRetryBrowserEvents(hostsCtl, onAuthChange)
    keysCtl.trigger()
    hostsCtl.trigger()
    return () => {
      unbindKeys()
      unbindHosts()
      if (keysCtlRef.current === keysCtl) keysCtlRef.current = null
      if (hostsCtlRef.current === hostsCtl) hostsCtlRef.current = null
    }
  }, [])

  const usedBy = (id: number) => (hosts ?? []).filter((h) => h.auth === 'key' && h.credential_id === id)
  const generate = useCallback(() => {
    setDialog(<GenerateDialog onClose={() => setDialog(null)} onDone={() => load()} hosts={hostsRef.current ?? []} />)
  }, [load])
  const importKey = useCallback(() => {
    setDialog(<ImportDialog onClose={() => setDialog(null)} onDone={load} />)
  }, [load])
  const lastTriggerSeq = useRef(0)
  const onActionConsumedRef = useRef(onActionConsumed)
  onActionConsumedRef.current = onActionConsumed
  useEffect(() => {
    if (!actionTrigger || actionTrigger.seq === lastTriggerSeq.current) return
    lastTriggerSeq.current = actionTrigger.seq
    onActionConsumedRef.current?.()
    if (actionTrigger.kind === 'generate') generate()
    else if (actionTrigger.kind === 'import') importKey()
  }, [actionTrigger, generate, importKey])
  const closeInspector = useCallback(
    (restoreFocus?: boolean) => {
      const prevId = open
      focusInspectorOnOpenRef.current = false
      setOpen(null)
      if (restoreFocus && overlayInspector && prevId !== null) {
        requestAnimationFrame(() => {
          pageEl.current?.querySelector<HTMLElement>(`tr[data-key-id="${prevId}"]`)?.focus()
        })
      }
    },
    [open, overlayInspector],
  )
  useEffect(() => {
    if (!desk || !overlayInspector || open === null) return
    if (!focusInspectorOnOpenRef.current) return
    focusInspectorOnOpenRef.current = false
    requestAnimationFrame(() => {
      inspectorCloseRef.current?.focus()
    })
  }, [desk, overlayInspector, open])
  useEffect(() => {
    if (!desk || open === null) return
    const onEsc = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      if (document.documentElement.classList.contains('modal-open')) return
      e.preventDefault()
      closeInspector(true)
    }
    window.addEventListener('keydown', onEsc)
    return () => window.removeEventListener('keydown', onEsc)
  }, [desk, open, closeInspector])
  const keysPaletteRef = useRef<(a: PaletteAction) => void>(() => {})
  keysPaletteRef.current = (a) => {
    if (a.type === 'keys-generate') generate()
    else if (a.type === 'keys-import') importKey()
  }
  useEffect(() => {
    const pending = consumePendingPaletteAction(
      (a): a is Extract<PaletteAction, { type: 'keys-generate' | 'keys-import' }> =>
        a.type === 'keys-generate' || a.type === 'keys-import',
    )
    if (pending) keysPaletteRef.current(pending)
    const onAct = (e: Event) => {
      const detail = (e as CustomEvent<PaletteAction>).detail
      if (detail && (detail.type === 'keys-generate' || detail.type === 'keys-import')) {
        consumePendingPaletteAction((a): a is PaletteAction => a.type === detail.type)
        keysPaletteRef.current(detail)
      }
    }
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      window.addEventListener(PALETTE_ACTION_EVENT, onAct)
    }
    return () => {
      if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
        window.removeEventListener(PALETTE_ACTION_EVENT, onAct)
      }
    }
  }, [])
  const keyMenu = (k: KeyCred) => [
    {
      label: t('keys.copyPublic'),
      icon: <Copy size={16} />,
      onSelect: () => {
        void copyText(k.public_key).then((ok) => {
          if (ok) toast(t('common.copied'))
        })
      },
    },
    {
      label: t('common.delete'),
      icon: <Trash2 size={16} />,
      danger: true,
      onSelect: () => {
        const msg = buildDeleteKeyConfirm({
          keyId: k.id,
          keyName: k.name,
          hosts: hostsFailed ? null : hosts,
          tr: (key, params) => t(key, params),
        })
        let switchedDialog = false
        setDialog(
          <Confirm
            title={msg.title}
            body={msg.body}
            confirm={t('common.delete')}
            danger
            onClose={() => {
              if (!switchedDialog) setDialog(null)
            }}
            onConfirm={async () => {
              try {
                await api('DELETE', '/api/credentials/' + k.id)
              } catch (err) {
                if (err instanceof ApiError && err.status === 409 && err.code === 'in_use') {
                  const rawNames = Array.isArray(err.extra?.hosts)
                    ? err.extra.hosts.filter((x): x is string => typeof x === 'string')
                    : []
                  let latestHosts = hostsFailed ? null : hosts
                  if (!snapshotMatchesInUseNames(k.id, rawNames, latestHosts)) {
                    try {
                      latestHosts = await api<Host[]>('GET', '/api/hosts')
                      setHosts(latestHosts)
                      setHostsFailed(false)
                    } catch {
                      // Fall back to existing snapshot + names returned in 409 response.
                    }
                  }
                  const resolved = resolveInUseHosts(k.id, rawNames, latestHosts)
                  switchedDialog = true
                  setDialog(
                    <KeyInUseDialog
                      keyName={k.name}
                      usedHosts={resolved.linked}
                      fallbackNames={resolved.unlinkedNames}
                      onClose={() => setDialog(null)}
                    />,
                  )
                  return
                }
                throw err
              }
              toast(t('keys.deletedToast', { name: k.name }))
              load()
            }}
          />,
        )
      },
    },
  ]

  const list = keys ?? []
  const effectiveQ = (searchQuery !== undefined ? searchQuery : localQ).trim().toLowerCase()
  const filteredKeys = effectiveQ
    ? list.filter((k) =>
        [k.name, k.fingerprint || '', k.public_key].some((x) => x.toLowerCase().includes(effectiveQ)),
      )
    : list

  const renderDeskKeysContent = () => {
    const selectedKey = open !== null ? filteredKeys.find((k) => k.id === open) ?? null : null
    const at = selectedKey ? filteredKeys.findIndex((k) => k.id === selectedKey.id) : -1
    const go = (idx: number) => {
      const target = filteredKeys[Math.max(0, Math.min(filteredKeys.length - 1, idx))]
      if (!target) return
      setOpen(target.id)
      pageEl.current?.querySelector<HTMLElement>(`tr[data-key-id="${target.id}"]`)?.focus()
    }
    const selUsed = selectedKey && hosts ? usedBy(selectedKey.id) : null
    return (
      <>
        <div className="desk-body">
          {failed && <LoadError onRetry={retryKeys} />}
          {keys === null && !failed && <p className="loading">{t('common.loading')}</p>}
          {keys && keys.length === 0 && (
            <EmptyState
              icon={<KeyRound size={20} strokeWidth={1.75} />}
              title={t('keys.empty')}
              body={t('keys.emptyBody')}
              action={
                <div className="btn-row">
                  <button type="button" className="btn btn-primary" onClick={generate}>
                    <Plus size={15} />
                    {t('keys.generate')}
                  </button>
                  <button type="button" className="btn" onClick={importKey}>
                    <Import size={15} />
                    {t('keys.import')}
                  </button>
                </div>
              }
            />
          )}
          {keys && keys.length > 0 && filteredKeys.length === 0 && (
            <p className="page-none">
              {t('hosts.noMatchAll')}
              {searchQuery === undefined && (
                <>
                  {' '}
                  <button type="button" className="link-btn" onClick={() => setLocalQ('')}>
                    {t('common.clearSearch')}
                  </button>
                </>
              )}
            </p>
          )}
        </div>
        {filteredKeys.length > 0 && (
          <div className="desk-split hosts-desk-split">
            <div className="desk-split-main">
              <table className="desk-table keys-desk-table" aria-label={t('keys.title')}>
                <thead>
                  <tr>
                    <th className="keys-col-name">{t('keys.col.name')}</th>
                    <th className="keys-col-fp">{t('keys.col.fingerprint')}</th>
                    <th className="keys-col-hosts">{t('keys.col.hosts')}</th>
                    <th className="keys-col-created">{t('keys.col.created')}</th>
                    <th className="keys-col-acts">
                      <span className="sr-only">{t('hosts.col.actions')}</span>
                    </th>
                  </tr>
                </thead>
                <tbody
                  onKeyDown={(e) => {
                    const hit = deskRowKey(e)
                    if (!hit) return
                    const rowKeyId = Number((e.target as HTMLElement).closest('tr')?.dataset.keyId)
                    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
                      e.preventDefault()
                      const from =
                        at >= 0
                          ? at
                          : filteredKeys.findIndex((k) => k.id === rowKeyId)
                      go(from < 0 ? 0 : from + (e.key === 'ArrowDown' ? 1 : -1))
                    } else if (hit === 'row' && (e.key === 'Enter' || e.key === ' ')) {
                      e.preventDefault()
                      if (Number.isFinite(rowKeyId) && rowKeyId > 0) {
                        if (overlayInspector) {
                          if (open === rowKeyId) {
                            inspectorCloseRef.current?.focus()
                          } else {
                            focusInspectorOnOpenRef.current = true
                          }
                        }
                        setOpen(rowKeyId)
                      }
                    } else if (e.key === 'Escape' && open !== null) {
                      e.preventDefault()
                      closeInspector(true)
                    }
                  }}
                >
                  {filteredKeys.map((k, idx) => {
                    const isSel = open === k.id
                    const used = hosts ? usedBy(k.id) : null
                    return (
                      <tr
                        key={k.id}
                        data-key-id={k.id}
                        className={isSel ? 'is-sel' : undefined}
                        aria-selected={isSel}
                        tabIndex={isSel || (at < 0 && idx === 0) ? 0 : -1}
                        onClick={() => setOpen(isSel ? null : k.id)}
                        onContextMenu={(e) => {
                          if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                          e.preventDefault()
                          setOpen(k.id)
                          setCtxMenu({
                            key: k,
                            anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                            trigger: e.currentTarget,
                          })
                        }}
                      >
                        <td className="keys-col-name">
                          <span className="desk-name">
                            <KeyRound size={14} strokeWidth={1.75} className="keys-desk-ic" aria-hidden="true" />
                            <span className="desk-ellipsis">{k.name}</span>
                          </span>
                        </td>
                        <td className="desk-mono keys-col-fp">
                          <span className="desk-ellipsis" title={k.fingerprint || k.public_key}>
                            {k.fingerprint || shortKey(k.public_key)}
                          </span>
                        </td>
                        <td className="keys-col-hosts">
                          <span className="desk-ellipsis desk-dim">
                            {used === null
                              ? '…'
                              : used.length === 0
                                ? t('keys.usedByNone')
                                : used.map((h) => h.name).join(', ')}
                          </span>
                        </td>
                        <td className="desk-dim keys-col-created" title={formatDateTime(k.created_at * 1000)}>
                          {relTime(k.created_at)}
                        </td>
                        <td className="keys-col-acts" onClick={(e) => e.stopPropagation()}>
                          <span className="desk-row-acts">
                            <CopyKey text={k.public_key} name={k.name} />
                            <Menu
                              label={k.name}
                              heading={k.name}
                              button={(o, toggle) => (
                                <button
                                  type="button"
                                  className="icon-btn hosts-row-more"
                                  aria-label={joinLabel(t('common.more'), k.name)}
                                  aria-expanded={o}
                                  onClick={(e) => {
                                    e.stopPropagation()
                                    toggle(e)
                                  }}
                                >
                                  <MoreHorizontal size={15} />
                                </button>
                              )}
                              items={() => keyMenu(k)}
                            />
                          </span>
                        </td>
                      </tr>
                    )
                  })}
                </tbody>
              </table>
            </div>
            {selectedKey && (
              <aside className="desk-aside hosts-inspector" aria-label={selectedKey.name}>
                <div className="hosts-inspector-head">
                  <div className="hosts-inspector-title">
                    <h2>{selectedKey.name}</h2>
                    <span className="hosts-inspector-sub" title={formatDateTime(selectedKey.created_at * 1000)}>
                      {relTime(selectedKey.created_at)}
                    </span>
                  </div>
                  <button
                    ref={inspectorCloseRef}
                    type="button"
                    className="icon-btn hosts-inspector-close"
                    aria-label={t('common.close')}
                    title={t('common.close')}
                    onClick={() => closeInspector(true)}
                  >
                    <X size={15} />
                  </button>
                </div>
                <div className="hosts-inspector-body">
                  <dl className="hosts-insp-kv">
                    <div className="hosts-insp-kv-row is-stack">
                      <dt>{t('keys.col.fingerprint')}</dt>
                      <dd className="mono hosts-insp-fp">{selectedKey.fingerprint || '—'}</dd>
                    </div>
                    <div className="hosts-insp-kv-row is-stack">
                      <dt>{t('keys.publicKey')}</dt>
                      <dd>
                        <div className="pubkey">
                          <code>{selectedKey.public_key}</code>
                          <CopyButton text={selectedKey.public_key} />
                        </div>
                      </dd>
                    </div>
                    <div className="hosts-insp-kv-row is-stack">
                      <dt>{t('keys.usedBy')}</dt>
                      <dd>
                        {hostsFailed ? (
                          <>
                            {t('keys.usedByFailed')}{' '}
                            <button type="button" className="link-btn" onClick={retryHosts}>
                              {t('common.retry')}
                            </button>
                          </>
                        ) : selUsed === null ? (
                          '…'
                        ) : selUsed.length === 0 ? (
                          t('keys.usedByNone')
                        ) : (
                          <ul className="keys-used-links">
                            {selUsed.map((h) => (
                              <li key={h.id}>
                                <AppLink href={`/hosts/${h.id}/edit`}>{h.name}</AppLink>
                              </li>
                            ))}
                          </ul>
                        )}
                      </dd>
                    </div>
                  </dl>
                  <div className="hosts-insp-actions">
                    <CopyButton text={selectedKey.public_key} label={t('host.copyPubKey')} />
                  </div>
                </div>
              </aside>
            )}
          </div>
        )}
      </>
    )
  }

  const ctxMenuLayer = ctxMenu ? (
    <MenuLayer
      label={ctxMenu.key.name}
      heading={ctxMenu.key.name}
      anchor={ctxMenu.anchor}
      at="point"
      sheet={false}
      trigger={() => ctxMenu.trigger}
      items={keyMenu(ctxMenu.key)}
      onClose={() => setCtxMenu(null)}
    />
  ) : null

  if (desk && embedded) {
    return (
      <div className="keys-desk-embedded" ref={pageEl as React.RefObject<HTMLDivElement>}>
        {renderDeskKeysContent()}
        {ctxMenuLayer}
        {dialog}
      </div>
    )
  }

  if (desk && !embedded) {
    return (
      <>
        <main className="page page-desk keys-desk-page" ref={pageEl}>
          <header className="desk-bar hosts-head hosts-desk-bar">
            <h1>{t('hosts.title')}</h1>
            <div className="seg hosts-tab-seg" role="tablist" aria-label={t('hosts.title')}>
              <button type="button" role="tab" aria-selected={false} aria-pressed={false} onClick={() => navigate('/hosts')}>
                {t('hosts.tab.hosts')}
              </button>
              <button type="button" role="tab" aria-selected={true} aria-pressed={true}>
                {t('hosts.tab.keys')}
                {keys !== null && <span className="hosts-tab-n tnum">{keys.length}</span>}
              </button>
            </div>
            <div className="spacer" />
            {list.length > 0 && (
              <label className="page-search desk-search">
                <Search size={14} aria-hidden="true" />
                <input
                  type="search"
                  value={localQ}
                  onChange={(e) => setLocalQ(e.target.value)}
                  placeholder={t('hosts.searchAll')}
                  aria-label={t('hosts.searchAll')}
                />
              </label>
            )}
            <button type="button" className="btn desk-btn" onClick={importKey}>
              <Import size={14} aria-hidden="true" />
              <span>{t('keys.import')}</span>
            </button>
            <button type="button" className="btn btn-primary desk-btn" onClick={generate}>
              <Plus size={14} aria-hidden="true" />
              <span>{t('keys.generate')}</span>
            </button>
          </header>
          {renderDeskKeysContent()}
        </main>
        {ctxMenuLayer}
        {dialog}
      </>
    )
  }

  const keysBody = (
    <div className="hosts-wrap">
      {embedded && !(keys && keys.length === 0) && (
        <div className="keys-embedded-bar">
          <p className="lead keys-intro">{t('keys.intro')}</p>
          <div className="keys-head-acts">
            <button
              type="button"
              className="btn keys-import-btn"
              onClick={importKey}
              aria-label={t('keys.import')}
              title={t('keys.import')}
            >
              <Import size={16} aria-hidden="true" />
              <span className="keys-act-label">{t('keys.import')}</span>
            </button>
            <button type="button" className="btn btn-primary" onClick={generate}>
              <Plus size={16} aria-hidden="true" />
              {t('keys.generate')}
            </button>
          </div>
        </div>
      )}
      {!embedded && <p className="lead keys-intro">{t('keys.intro')}</p>}
      {failed && <LoadError onRetry={retryKeys} />}
      {keys === null && !failed && <p className="loading">{t('common.loading')}</p>}
      {keys && keys.length === 0 && (
        <EmptyState
          icon={<KeyRound size={20} strokeWidth={1.75} />}
          title={t('keys.empty')}
          body={t('keys.emptyBody')}
          action={
            <div className="btn-row">
              <button type="button" className="btn btn-primary" onClick={generate}>
                <Plus size={16} />
                {t('keys.generate')}
              </button>
              <button type="button" className="btn" onClick={importKey}>
                <Import size={16} />
                {t('keys.import')}
              </button>
            </div>
          }
        />
      )}
      {list.length > 0 && (
        <section className="hosts-section" aria-labelledby="keys-list-title">
          <div className="hosts-sec-head">
            <h2 id="keys-list-title">
              {t('keys.title')}
              <span className="hosts-sec-count">{list.length}</span>
            </h2>
          </div>
          <ul className="hosts-group">
            {list.map((k) => {
              const isOpen = open === k.id
              const used = hosts ? usedBy(k.id) : null
              const subParts = [k.fingerprint || shortKey(k.public_key)]
              if (used !== null) {
                subParts.push(
                  used.length === 0
                    ? t('keys.usedByNone')
                    : t(used.length === 1 ? 'keys.usedCountOne' : 'keys.usedCount', { n: used.length }),
                )
              }
              return (
                <li key={k.id} className="hosts-item keys-item">
                  <div
                    className="hosts-row-shell keys-row-shell"
                    onContextMenu={(e) => {
                      if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                      e.preventDefault()
                      setCtxMenu({
                        key: k,
                        anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                        trigger: e.currentTarget.querySelector<HTMLElement>('.hosts-row-hit') ?? e.currentTarget,
                      })
                    }}
                  >
                    <button
                      type="button"
                      className="hosts-row-hit"
                      aria-expanded={isOpen}
                      aria-label={k.name}
                      onClick={() => setOpen(isOpen ? null : k.id)}
                    />
                    <span className="hosts-row-icon" aria-hidden="true">
                      <KeyRound size={18} strokeWidth={1.75} />
                    </span>
                    <span className="hosts-row-body">
                      <span className="hosts-row-title">{k.name}</span>
                      <span className="hosts-row-sub keys-row-sub">{subParts.join(' · ')}</span>
                      <span className="hosts-row-meta-sub" title={formatDateTime(k.created_at * 1000)}>
                        {relTime(k.created_at)}
                      </span>
                    </span>
                    <span className="hosts-row-trail keys-row-trail">
                      <span className="hosts-row-meta" title={formatDateTime(k.created_at * 1000)}>
                        {relTime(k.created_at)}
                      </span>
                      <CopyKey text={k.public_key} name={k.name} />
                      <Menu
                        label={k.name}
                        heading={k.name}
                        button={(o, toggle) => (
                          <button
                            type="button"
                            className="icon-btn hosts-row-more"
                            aria-label={joinLabel(t('common.more'), k.name)}
                            aria-expanded={o}
                            onClick={(e) => {
                              e.stopPropagation()
                              toggle(e)
                            }}
                          >
                            <MoreHorizontal size={16} />
                          </button>
                        )}
                        items={() => keyMenu(k)}
                      />
                      <ChevronRight
                        className={'hosts-row-chev keys-row-chev' + (isOpen ? ' is-open' : '')}
                        size={16}
                        strokeWidth={1.75}
                        aria-hidden="true"
                      />
                    </span>
                  </div>
                  {isOpen && (
                    <div className="keys-detail">
                      <dl className="keys-detail-list">
                        <div>
                          <dt>{t('keys.col.fingerprint')}</dt>
                          <dd className="mono">{k.fingerprint || '—'}</dd>
                        </div>
                        <div>
                          <dt>{t('keys.publicKey')}</dt>
                          <dd>
                            <div className="pubkey">
                              <code>{k.public_key}</code>
                              <CopyButton text={k.public_key} />
                            </div>
                          </dd>
                        </div>
                        <div>
                          <dt>{t('keys.usedBy')}</dt>
                          <dd>
                            {hostsFailed ? (
                              <>
                                {t('keys.usedByFailed')}{' '}
                                <button type="button" className="link-btn" onClick={retryHosts}>
                                  {t('common.retry')}
                                </button>
                              </>
                            ) : used === null ? (
                              '…'
                            ) : used.length === 0 ? (
                              t('keys.usedByNone')
                            ) : (
                              <ul className="keys-used-links">
                                {used.map((h) => (
                                  <li key={h.id}>
                                    <AppLink href={`/hosts/${h.id}/edit`}>{h.name}</AppLink>
                                  </li>
                                ))}
                              </ul>
                            )}
                          </dd>
                        </div>
                      </dl>
                    </div>
                  )}
                </li>
              )
            })}
          </ul>
        </section>
      )}
    </div>
  )

  if (embedded) {
    return (
      <>
        {keysBody}
        {ctxMenuLayer}
        {dialog}
      </>
    )
  }

  return (
    <>
      <main className="hosts-page keys-page">
        <header className="hosts-head">
          <div className="page-head hosts-head-inner">
            <h1>{t('keys.title')}</h1>
            <div className="spacer" />
            {!(keys && keys.length === 0) && (
              <div className="keys-head-acts">
                <button
                  type="button"
                  className="btn keys-import-btn"
                  onClick={importKey}
                  aria-label={t('keys.import')}
                  title={t('keys.import')}
                >
                  <Import size={16} aria-hidden="true" />
                  <span className="keys-act-label">{t('keys.import')}</span>
                </button>
                <button type="button" className="btn btn-primary" onClick={generate}>
                  <Plus size={16} aria-hidden="true" />
                  {t('keys.generate')}
                </button>
              </div>
            )}
          </div>
        </header>

        {keysBody}
      </main>
      {ctxMenuLayer}
      {dialog}
    </>
  )
}

function KeyInUseDialog({
  keyName,
  usedHosts,
  fallbackNames,
  onClose,
}: {
  keyName: string
  usedHosts: Host[]
  fallbackNames: string[]
  onClose: () => void
}) {
  const total = usedHosts.length + fallbackNames.length
  return (
    <Dialog
      title={t('keys.deleteBlockedTitle', { name: keyName })}
      onClose={onClose}
      icon={<KeyRound size={18} />}
      tone="warn"
    >
      <p className="lead">
        {total > 0
          ? t(total === 1 ? 'keys.deleteBlockedBodyOne' : 'keys.deleteBlockedBody', { n: total })
          : t('error.in_use')}
      </p>
      {total > 0 && (
        <ul className="keys-used-links keys-blocked-list">
          {usedHosts.map((h) => (
            <li key={h.id}>
              <AppLink href={`/hosts/${h.id}/edit`} onClick={onClose}>
                {h.name}
              </AppLink>
            </li>
          ))}
          {fallbackNames.map((name, idx) => (
            <li key={`fallback-${idx}`}>{name}</li>
          ))}
        </ul>
      )}
      <div className="dialog-actions">
        <button type="button" className="btn btn-primary" onClick={onClose}>
          {t('common.close')}
        </button>
      </div>
    </Dialog>
  )
}

// The row's copy button, named for its key (not a bare "Copy" read out
// in a list of them — ux1101 PG-15).
function CopyKey({ text, name }: { text: string; name: string }) {
  const [done, setDone] = useState(false)
  const label = t('keys.copyPublicNamed', { name })
  return (
    <button
      type="button"
      className="icon-btn hosts-row-more keys-row-copy"
      aria-label={label}
      title={t('keys.copyPublic')}
      onClick={async (e) => {
        e.stopPropagation()
        if (await copyText(text)) {
          setDone(true)
          setTimeout(() => setDone(false), 1500)
        }
      }}
    >
      {done ? <Check size={16} /> : <Copy size={16} />}
    </button>
  )
}

function GenerateDialog({ onClose, onDone, hosts }: { onClose: () => void; onDone: () => void; hosts: Host[] }) {
  const toast = useToast()
  const [name, setName] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [made, setMade] = useState<KeyCred | null>(null)
  const [installMode, setInstallMode] = useState(false)
  const [hostId, setHostId] = useState<number>(() => hosts[0]?.id ?? 0)
  const [installPw, setInstallPw] = useState('')
  const [switchToKey, setSwitchToKey] = useState(true)
  const [installing, setInstalling] = useState(false)
  const [installRes, setInstallRes] = useState<HostCheck | null>(null)
  const [installErr, setInstallErr] = useState('')
  const [keepCorrald, setKeepCorrald] = useState<boolean | null>(null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy) return
    setBusy(true)
    try {
      setMade(await api<KeyCred>('POST', '/api/credentials', { name, mode: 'generate' }))
      onDone()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }

  const runInstall = async (acceptFingerprint?: string, keepCorraldOpt?: boolean) => {
    const targetHost = hosts.find((h) => h.id === hostId) ?? hosts[0]
    if (!made || !targetHost || !installPw || installing) return
    setInstalling(true)
    setInstallErr('')
    setInstallRes(null)
    try {
      const r = await api<HostCheck & { switched?: boolean }>(
        'POST',
        '/api/hosts/install-key',
        {
          id: targetHost.id,
          name: targetHost.name,
          address: targetHost.address,
          port: targetHost.port,
          username: targetHost.username,
          auth: 'key',
          credential_id: made.id,
          jump_host_id: targetHost.jump_host_id,
          tmux_socket: targetHost.tmux_socket ?? '',
          version: targetHost.version,
          install_password: installPw,
          switch_to_key: switchToKey,
          verify_first_use: true,
          ...(acceptFingerprint ? { accept_fingerprint: acceptFingerprint } : {}),
          ...(keepCorraldOpt !== undefined ? { keep_corrald: keepCorraldOpt } : {}),
        },
        { timeoutMs: 90000 },
      )
      if (r.ok) {
        setInstallPw('')
        onDone()
        toast(t(r.switched ? 'keys.installDoneSwitched' : 'keys.installDoneAdded', { name: targetHost.name }))
        onClose()
        return
      }
      if (r.stage === 'hostkey' && r.reason === 'changed') setKeepCorrald(null)
      setInstallRes(r)
    } catch (err) {
      setInstallErr(errorText(err))
    } finally {
      setInstalling(false)
    }
  }

  // Made: its public key, plus direct path to install on an existing host or add a new host (D12).
  if (made) {
    if (installMode && hosts.length > 0) {
      const targetHost = hosts.find((h) => h.id === hostId) ?? hosts[0]
      const hostKeyPrompt = installRes && !installRes.ok && installRes.stage === 'hostkey' && (installRes.reason === 'unknown' || installRes.reason === 'changed') && installRes.fingerprint
      return (
        <Dialog
          title={hostKeyPrompt ? t(installRes.reason === 'unknown' ? 'hostkey.firstTitle' : 'hostkey.title') : t('keys.installOnHost')}
          onClose={() => !installing && onClose()}
          busy={installing}
          icon={<Upload size={18} />}
        >
          {hostKeyPrompt ? (
            <HostKeyConfirmBody
              mode={installRes.reason === 'unknown' ? 'first' : 'changed'}
              hostName={targetHost.name}
              expected={installRes.expected}
              got={installRes.fingerprint!}
              corraldEnabled={installRes.corrald_enabled}
              keepCorrald={keepCorrald}
              onKeepCorraldChange={setKeepCorrald}
              busy={installing}
              confirmLabel={t(installRes.reason === 'unknown' ? 'hostkey.firstTrustContinue' : 'hostkey.trustTest')}
              onCancel={() => setInstallRes(null)}
              onConfirm={() => void runInstall(installRes.fingerprint, installRes.corrald_enabled ? (keepCorrald ?? false) : undefined)}
            />
          ) : (
            <form
              className="form"
              onSubmit={(e) => {
                e.preventDefault()
                void runInstall()
              }}
              noValidate
            >
              <Field label={t('keys.installSelectHost')} htmlFor="k-install-host">
                <select
                  id="k-install-host"
                  className="select"
                  value={targetHost.id}
                  disabled={installing}
                  onChange={(e) => {
                    setHostId(Number(e.target.value))
                    setInstallRes(null)
                    setInstallErr('')
                  }}
                >
                  {hosts.map((h) => (
                    <option key={h.id} value={h.id}>
                      {`${h.name} (${h.username}@${h.address}${h.port !== 22 ? ':' + h.port : ''})`}
                    </option>
                  ))}
                </select>
              </Field>
              <Field
                label={t('host.install.password')}
                htmlFor="k-install-pass"
                hint={t('host.install.passwordHint')}
                error={installRes && !installRes.ok && installRes.field === 'install_password' ? checkText(installRes, 'key') : undefined}
              >
                <input
                  id="k-install-pass"
                  className="input"
                  type="password"
                  autoComplete="off"
                  value={installPw}
                  disabled={installing}
                  onChange={(e) => setInstallPw(e.target.value)}
                />
              </Field>
              <div className="alert-checks">
                <label>
                  <input
                    type="checkbox"
                    checked={switchToKey}
                    disabled={installing}
                    onChange={(e) => setSwitchToKey(e.target.checked)}
                  />
                  <span>{t('keys.installSwitchToKey')}</span>
                </label>
              </div>
              {installRes && !installRes.ok && installRes.field !== 'install_password' && (
                <div className="host-check is-bad" role="alert">
                  <TriangleAlert size={18} aria-hidden="true" />
                  <div className="host-check-text">
                    <p>{checkText(installRes, 'key')}</p>
                  </div>
                </div>
              )}
              {installErr && <p className="err" role="alert">{installErr}</p>}
              <div className="dialog-actions">
                <button type="button" className="btn" onClick={() => setInstallMode(false)} disabled={installing}>
                  {t('common.back')}
                </button>
                <button className="btn btn-primary" disabled={installing || !installPw} aria-busy={installing}>
                  {installing ? t('host.connecting') : t('host.install.go')}
                </button>
              </div>
            </form>
          )}
        </Dialog>
      )
    }
    return (
      <Dialog title={t('keys.generate')} onClose={onClose} icon={<KeyRound size={18} />}>
        <p className="lead">{t('keys.generatedLead')}</p>
        <div className="pubkey">
          <code>{made.public_key}</code>
        </div>
        <div className="dialog-actions" ref={(el) => el?.querySelector<HTMLElement>('button')?.focus()}>
          <CopyButton text={made.public_key} label={t('keys.copyPublic')} />
          {hosts.length > 0 ? (
            <button
              type="button"
              className="btn"
              onClick={() => {
                setHostId(hosts[0].id)
                setInstallMode(true)
              }}
            >
              <Upload size={16} aria-hidden="true" />
              {t('keys.installOnHost')}
            </button>
          ) : (
            <button
              type="button"
              className="btn"
              onClick={() => {
                onClose()
                navigate(`/hosts/new?key=${made.id}`)
              }}
            >
              <Plus size={16} aria-hidden="true" />
              {t('keys.addHostWithKey')}
            </button>
          )}
          <button className="btn btn-primary" onClick={onClose}>{t('common.close')}</button>
        </div>
      </Dialog>
    )
  }
  return (
    // (Not closed by a stray press with a name typed or the key being made: ux1101 PG-03.)
    <Dialog title={t('keys.generate')} onClose={onClose} busy={busy} guard={!!name.trim()} icon={<KeyRound size={18} />}>
      <form className="form" onSubmit={submit}>
        <Field label={t('keys.name')} htmlFor="k-name" error={error}>
          <input id="k-name" className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder={t('keys.namePlaceholder')} required />
        </Field>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onClose}>{t('common.cancel')}</button>
          <button className="btn btn-primary" disabled={busy || !name.trim()}>{t('keys.generate')}</button>
        </div>
      </form>
    </Dialog>
  )
}

// A key file larger than this is not one (an RSA 4096 key in PEM is some 3.3 KB).
const KEY_FILE_MAX = 64 << 10

function readFileWithReader(file: File, activeReaderRef: React.MutableRefObject<FileReader | null>): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    activeReaderRef.current = reader
    reader.onload = () => {
      if (activeReaderRef.current === reader) activeReaderRef.current = null
      if (typeof reader.result === 'string') resolve(reader.result)
      else reject(new Error('non-text key file'))
    }
    reader.onerror = () => {
      if (activeReaderRef.current === reader) activeReaderRef.current = null
      reject(reader.error ?? new Error('read failed'))
    }
    reader.onabort = () => {
      if (activeReaderRef.current === reader) activeReaderRef.current = null
      reject(new Error('aborted'))
    }
    reader.readAsText(file)
  })
}

export function isPublicKeyFileOrText(fileName: string, text: string): boolean {
  if (/\.pub$/i.test(fileName.trim())) return true
  const trimmed = text.trim()
  if (!trimmed) return false
  return /^(ssh-|ecdsa-|sk-)[A-Za-z0-9@.-]+ [A-Za-z0-9+/=]+/.test(trimmed)
}

// (Also the host form's, which selects the key imported: it is given it.)
export function ImportDialog({
  onClose,
  onDone,
  initialFile,
}: {
  onClose: () => void
  onDone: (k: KeyCred) => void
  initialFile?: File | null
}) {
  const [name, setName] = useState('')
  const [pk, setPk] = useState('')
  const [phrase, setPhrase] = useState('')
  const [showPhrase, setShowPhrase] = useState(false)
  const [loadedFileName, setLoadedFileName] = useState('')
  const [readingFile, setReadingFile] = useState(false)
  const [error, setError] = useState<{ field?: string; text: string } | null>(null)
  const [busy, setBusy] = useState(false)
  const [over, setOver] = useState(false)
  const picker = useRef<HTMLInputElement>(null)
  const phraseRef = useRef<HTMLInputElement>(null)
  const activeReaderRef = useRef<FileReader | null>(null)
  // (Files are dropped with a mouse: on a phone, nothing to say of it.)
  const canDrop = typeof window !== 'undefined' && window.matchMedia('(pointer: fine)').matches

  // (The last file picked only: one read slower before it does not come after it.)
  const reading = useRef(0)

  const cancelActiveRead = useCallback(() => {
    reading.current++
    if (activeReaderRef.current) {
      try {
        activeReaderRef.current.abort()
      } catch {
        // ignore
      }
      activeReaderRef.current = null
    }
    setReadingFile(false)
  }, [])

  const clearLoadedKey = useCallback(() => {
    setPk('')
    setLoadedFileName('')
  }, [])

  // Wipe private key plaintext from component state on close or unmount.
  const clearSecrets = useCallback(() => {
    cancelActiveRead()
    setPk('')
    setPhrase('')
    setLoadedFileName('')
  }, [cancelActiveRead])
  useEffect(() => () => {
    reading.current++
    try {
      activeReaderRef.current?.abort()
    } catch {
      // ignore
    }
    activeReaderRef.current = null
    setReadingFile(false)
    setPk('')
    setPhrase('')
  }, [])
  const handleClose = () => {
    clearSecrets()
    onClose()
  }

  // A key file read here, in the browser (doc UI item 11, 11-25): its words put in the box, as
  // if pasted, and sent as those are; its name the key's, where none is typed. Any file may be
  // picked — a key's has no extension (id_ed25519) —; one too big, or a public key, is said so.
  const readKey = async (f: File | undefined): Promise<boolean> => {
    if (!f) return false
    cancelActiveRead()
    const n = ++reading.current
    if (f.size > KEY_FILE_MAX) {
      setPk('')
      setLoadedFileName('')
      setError({ field: 'private_key', text: t('keys.fileTooBig') })
      return true
    }
    let text = ''
    if (!/\.pub$/i.test(f.name.trim())) {
      clearLoadedKey()
      setError(null)
      setReadingFile(true)
      try {
        text = await readFileWithReader(f, activeReaderRef)
      } catch {
        if (n === reading.current) {
          setReadingFile(false)
          setPk('')
          setLoadedFileName('')
          setError({ field: 'private_key', text: t('host.keyFileReadErr') })
          return true
        }
        return false
      }
      if (n !== reading.current) return false
      setReadingFile(false)
    }
    // (A security key's too: sk-ssh-ed25519@openssh.com.)
    if (isPublicKeyFileOrText(f.name, text)) {
      setPk('')
      setLoadedFileName('')
      setError({ field: 'private_key', text: t('host.keyPubRejected') })
      return true
    }
    setError(null)
    setPk(text)
    setLoadedFileName(f.name)
    setName((v) => (v.trim() ? v : f.name.replace(/\.(pem|key|ppk|txt)$/i, ''))) // (as it is now: typed meanwhile, kept)
    return true
  }
  const initialFileDoneRef = useRef<File | null>(null)
  useEffect(() => {
    if (!initialFile || initialFileDoneRef.current === initialFile) return
    let active = true
    void readKey(initialFile).then((done) => {
      if (active && done) initialFileDoneRef.current = initialFile
    })
    return () => {
      active = false
      if (initialFileDoneRef.current !== initialFile) {
        cancelActiveRead()
      }
    }
  }, [initialFile, cancelActiveRead])
  const onDrop = (e: DragEvent) => {
    setOver(false)
    if (!e.dataTransfer.files.length) return // (words dragged in: the box's own)
    e.preventDefault()
    void readKey(e.dataTransfer.files[0])
  }
  const toggleShowPhrase = () => {
    const el = phraseRef.current
    const hadFocus = el !== null && document.activeElement === el
    const start = el?.selectionStart ?? null
    const end = el?.selectionEnd ?? null
    setShowPhrase((v) => !v)
    if (hadFocus && el) {
      requestAnimationFrame(() => {
        if (!el.isConnected) return
        el.focus({ preventScroll: true })
        if (start !== null && end !== null) {
          try {
            el.setSelectionRange(start, end)
          } catch {
            // ignore
          }
        }
      })
    }
  }
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (busy || readingFile) return
    if (isPublicKeyFileOrText('', pk)) {
      setError({ field: 'private_key', text: t('host.keyPubRejected') })
      return
    }
    setBusy(true)
    try {
      const created = await api<KeyCred>('POST', '/api/credentials', { name, mode: 'import', private_key: pk, passphrase: phrase })
      clearSecrets()
      onDone(created)
      onClose()
    } catch (err) {
      setError({ field: err instanceof ApiError ? err.field : undefined, text: errorText(err) })
      setBusy(false)
    }
  }
  const phraseEyeLabel = t(showPhrase ? 'login.hidePassword' : 'login.showPassword')
  return (
    <Dialog title={t('keys.import')} onClose={handleClose} busy={busy} guard={!!(name.trim() || pk.trim() || phrase || readingFile)} icon={<Import size={18} />}>
      <form className="form" onSubmit={submit}>
        <Field label={t('keys.name')} htmlFor="ki-name" error={error?.field === 'name' ? error.text : undefined}>
          <input
            id="ki-name"
            className="input"
            value={name}
            onChange={(e) => {
              setName(e.target.value)
              if (error?.field === 'name') setError(null)
            }}
            placeholder={t('keys.namePlaceholder')}
            required
          />
        </Field>
        <div className="key-field">
          <Field
            label={t('keys.privateKey')}
            htmlFor="ki-key"
            error={error?.field === 'private_key' ? error.text : undefined}
            hint={
              readingFile
                ? t('common.loading')
                : loadedFileName
                  ? t('host.keyFileLoaded', { name: loadedFileName })
                  : canDrop
                    ? t('host.keyDropHint')
                    : undefined
            }
          >
            <textarea
              id="ki-key"
              className={'textarea' + (over ? ' is-drop' : '')}
              value={pk}
              onChange={(e) => {
                cancelActiveRead()
                setPk(e.target.value)
                setLoadedFileName('')
                if (error?.field === 'private_key') setError(null)
              }}
              onDragOver={(e) => {
                if (![...e.dataTransfer.types].includes('Files')) return
                e.preventDefault()
                setOver(true)
              }}
              onDragLeave={() => setOver(false)}
              onDrop={onDrop}
              placeholder={t('keys.privateKeyPlaceholder')}
              spellCheck={false}
              autoCapitalize="none"
              autoCorrect="off"
              required
            />
          </Field>
          {/* (Beside the label, not in the hint's place: still there when an error is.) */}
          <button type="button" className="btn btn-ghost key-file-btn" onClick={() => picker.current?.click()}>
            <FileUp size={14} aria-hidden="true" />
            {t('host.keyImportFile')}
          </button>
          <input
            ref={picker}
            type="file"
            hidden
            onChange={(e) => {
              void readKey(e.target.files?.[0])
              e.target.value = '' // (the same file picked again reads again)
            }}
          />
        </div>
        <Field label={t('keys.passphrase')} htmlFor="ki-phrase" optional hint={t('keys.passphraseHint')} error={error?.field === 'passphrase' ? error.text : undefined}>
          <span className="input-eye">
            <input
              ref={phraseRef}
              id="ki-phrase"
              className="input"
              type={showPhrase ? 'text' : 'password'}
              autoComplete="off"
              value={phrase}
              onChange={(e) => {
                setPhrase(e.target.value)
                if (error?.field === 'passphrase') setError(null)
              }}
            />
            <button
              type="button"
              className="input-eye-btn"
              aria-label={phraseEyeLabel}
              aria-pressed={showPhrase}
              title={phraseEyeLabel}
              onMouseDown={(e) => e.preventDefault()}
              onClick={toggleShowPhrase}
            >
              {showPhrase ? <EyeOff size={16} aria-hidden="true" /> : <Eye size={16} aria-hidden="true" />}
            </button>
          </span>
        </Field>
        {error && !error.field && <p className="err">{error.text}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={handleClose}>{t('common.cancel')}</button>
          <button className="btn btn-primary" disabled={busy || readingFile || !name.trim() || !pk.trim()}>{t('keys.import')}</button>
        </div>
      </form>
    </Dialog>
  )
}
