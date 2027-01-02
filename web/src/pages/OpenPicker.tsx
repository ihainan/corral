import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { ChevronDown, Copy, CornerDownRight, Download, MoreHorizontal, Plus, Search, SquareTerminal, X } from 'lucide-react'
import { api, errorText, type HerdrInstallStatus, type Host, type HostChoices, type OpenChoice } from '../api'
import { joinLabel, relTime, t } from '../i18n'
import { navigate } from '../router'
import { usePrefs } from '../prefs'
import { local } from '../storage'
import { Dialog, Menu, MenuLayer, copyText, useToast, type MenuItem } from '../components/ui'
import { AccessTierBadge, AccessTierDetails, type AccessTierContext } from '../components/AccessTierBadge'
import { LazyDialogSlot, lazyRetry } from '../components/lazyDialog'

const HerdrInstallDialog = lazyRetry(() =>
  import('../components/HerdrInstallDialog').then((m) => ({ default: m.HerdrInstallDialog })),
)
import { dismissPlainHintHost, hostExperienceLevel, shouldShowPickerHerdrHint, syncHostInstallHintMuted } from '../terminal/accessHint'
import {
  PICKER_PAGE_SIZE,
  PICKER_SEARCH_THRESHOLD,
  filterUnopenedPickerSessions,
  openAnotherTabChoice,
  paginatePickerSessions,
  resolvePickerNewOptions,
} from '../terminal/openPickerLogic'
import {
  evaluateNewSessionName,
  isDuplicateMuxName,
  newSessionNameErrorKey,
} from '../terminal/sessionRenamePolicy'
import { MuxBadge, MuxIcon } from '../terminal/muxIcons'
import { runningChoiceLabel, runningChoiceName, sessionShortName } from '../terminal/sessionName'

// The last thing opened on a host, on this device: it is shown selected the
// next time.
const lastKey = (hostId: number) => 'corral.lastOpen.' + hostId

export function rememberChoice(hostId: number, c: OpenChoice) {
  local.set(lastKey(hostId), JSON.stringify({ kind: c.kind === 'tmux_new' ? 'tmux_new' : c.kind, name: c.name ?? '' }))
}

function lastChoice(hostId: number): OpenChoice | null {
  try {
    const v = JSON.parse(local.get(lastKey(hostId)) ?? 'null')
    return v && typeof v.kind === 'string' ? (v as OpenChoice) : null
  } catch {
    return null
  }
}

const same = (a: OpenChoice | null, b: OpenChoice) => !!a && a.kind === b.kind && (a.name ?? '') === (b.name ?? '')

// What to open on a host: its terminals running in Corral, its herdr (stopped
// ones too: opening one starts it) and tmux sessions, a new tmux or herdr
// session, or a plain shell. Each group is one list;
// a row is its name, with what else there is to know on the right.
export function OpenPicker(props: {
  host: Host
  found: HostChoices
  syncSeq?: number
  busy: boolean
  error?: string
  bannerError?: string
  onClearError?: () => void
  onHerdrInstalled?: (st: HerdrInstallStatus) => void
  onOpenHerdr?: () => void
  returnFocus?: () => HTMLElement | null
  onClose: () => void
  onPick: (c: OpenChoice) => void
}) {
  const { host, found, syncSeq } = props
  const c = found.choose
  const prefs = usePrefs()
  const toast = useToast()
  const last = lastChoice(host.id)
  const lastRef = useRef<HTMLButtonElement | null>(null)
  const nameInputRef = useRef<HTMLInputElement | null>(null)
  const focusNameOnOpenRef = useRef(false)
  const [picked, setPicked] = useState<OpenChoice | null>(null) // being opened
  const [nameOpen, setNameOpen] = useState(() => !!props.error)
  const [newName, setNewName] = useState('')
  const [newFocusKind, setNewFocusKind] = useState<'herdr_new' | 'tmux_new' | null>(null)
  const [tmuxFilter, setTmuxFilter] = useState('')
  const [tmuxLimit, setTmuxLimit] = useState(PICKER_PAGE_SIZE)
  const [localErr, setLocalErr] = useState('')
  const [tierOpen, setTierOpen] = useState(false)
  const [herdrSuggestOpen, setHerdrSuggestOpen] = useState(false)
  const [installHerdrOpen, setInstallHerdrOpen] = useState(false)
  const [hostHintsMuted, setHostHintsMuted] = useState(!!host.install_hints_muted)
  const [ctxMenu, setCtxMenu] = useState<{
    label: string
    copyValue: string
    onOpen: () => void
    anotherChoice?: OpenChoice | null
    anchor: DOMRect
    trigger: HTMLElement | null
  } | null>(null)
  useEffect(() => {
    setHostHintsMuted(syncHostInstallHintMuted(host.id, !!host.install_hints_muted, syncSeq))
  }, [host.id, host.install_hints_muted, syncSeq])
  const hasTmuxNew = !!(c.tmux || c.unknown)
  const hasHerdrNew = !!c.herdr
  const canNameNew = hasTmuxNew || hasHerdrNew
  const showNameInput = canNameNew && (nameOpen || !!props.error)
  useEffect(() => {
    if (props.error && canNameNew) setNameOpen(true)
  }, [props.error, canNameNew])
  useLayoutEffect(() => {
    if (showNameInput && focusNameOnOpenRef.current) {
      focusNameOnOpenRef.current = false
      nameInputRef.current?.focus()
    }
  }, [showNameInput])
  const toggleNameInput = () => {
    if (showNameInput) {
      focusNameOnOpenRef.current = false
      setNameOpen(false)
      setNewName('')
      setLocalErr('')
      props.onClearError?.()
    } else {
      focusNameOnOpenRef.current = true
      setNameOpen(true)
    }
  }
  const nameFeedback = evaluateNewSessionName(newName, {
    hasTmux: hasTmuxNew,
    hasHerdr: hasHerdrNew,
    focusKind: newFocusKind,
  })
  const liveMuxErr = (() => {
    if (!newName) return ''
    if (hasHerdrNew && !hasTmuxNew && nameFeedback.herdrError) {
      return nameFeedback.herdrError === 'too_long' ? t('sessionRename.tooLong') : t('sessionRename.invalidMux')
    }
    if (hasTmuxNew && nameFeedback.tmuxError && (!hasHerdrNew || !!nameFeedback.herdrError)) {
      if (nameFeedback.tmuxError === 'too_long') return t('sessionRename.tooLongTmux')
      if (nameFeedback.tmuxError === 'has_hash') return t('sessionRename.tmuxNoHash')
      if (nameFeedback.tmuxError === 'trailing_semicolon') return t('sessionRename.tmuxNoTrailingSemicolon')
      return t('sessionRename.invalidTmux')
    }
    return ''
  })()
  const nameErr = localErr || props.error || liveMuxErr
  const tmuxSavePreview = !nameErr && !nameFeedback.tmuxOnlyCompatible ? nameFeedback.tmuxPreview : null
  const newOptions = resolvePickerNewOptions({ herdr: c.herdr, tmux: c.tmux, unknown: c.unknown })

  const tmuxState = c.tmux ? 'installed' : c.unknown ? 'unknown' : 'missing'
  const herdrState = c.herdr ? 'installed' : c.unknown ? 'unknown' : 'missing'
  const corraldRunning = c.corrald_running ?? host.corrald_running ?? false
  const level =
    c.experience_level ??
    hostExperienceLevel({
      auth: host.auth,
      credential_unreadable: host.credential_unreadable,
      capabilities: { tmux: tmuxState, herdr: herdrState },
      corrald_running: corraldRunning,
    })
  const tierCtx: AccessTierContext = {
    hostId: host.id,
    hostName: host.name,
    hostTarget: `${host.username}@${host.address}`,
    hostVersion: host.version,
    level,
    auth: host.auth,
    credentialUnreadable: host.credential_unreadable,
    tmux: tmuxState,
    herdr: herdrState,
    os: host.capabilities?.os,
    distro: host.capabilities?.distro,
    corraldRunning,
    installHintsMuted: hostHintsMuted,
  }
  const showHerdrSuggest = shouldShowPickerHerdrHint({
    tmux: c.tmux,
    herdr: c.herdr,
    unknown: c.unknown,
    hostId: host.id,
    globalMode: prefs.installHints,
    hostMuted: hostHintsMuted,
  })
  const muteForHost = async () => {
    setHostHintsMuted(true)
    setHerdrSuggestOpen(false)
    dismissPlainHintHost(host.id)
    try {
      await api('PUT', `/api/hosts/${host.id}/install-hints`, { muted: true })
    } catch {
      /* local dismissal already persisted */
    }
  }
  // Focus starts on the remembered choice, else the first one (not on the
  // close button, which comes first in the dialog). Keep the dialog scrolled
  // to the top so "New" stays visible unless the focused row itself is below
  // the fold.
  useEffect(() => {
    const f = requestAnimationFrame(() => {
      if (nameInputRef.current && document.activeElement === nameInputRef.current) return
      const dialog = document.querySelector<HTMLElement>('.dialog.picker')
      const target = lastRef.current ?? dialog?.querySelector<HTMLButtonElement>('.pick-item:not(:disabled)') ?? null
      if (!target) return
      if (dialog) {
        dialog.scrollTop = 0
        const dRect = dialog.getBoundingClientRect()
        const tRect = target.getBoundingClientRect()
        const visibleAtTop = tRect.top >= dRect.top && tRect.bottom <= dRect.bottom
        target.focus({ preventScroll: true })
        if (!visibleAtTop) target.scrollIntoView({ block: 'nearest' })
      } else {
        target.focus({ preventScroll: true })
      }
    })
    return () => cancelAnimationFrame(f)
  }, [])

  // Sessions already open in Corral appear once under "Running" above;
  // opening another tab on the same mux session lives in that row's secondary menu.
  const unopened = filterUnopenedPickerSessions(found)
  const tmuxPage = paginatePickerSessions(unopened.tmux, tmuxFilter, tmuxLimit)
  const showTmuxSearch = unopened.tmux.length > PICKER_SEARCH_THRESHOLD

  const pickChoice = (choice: OpenChoice) => {
    if (choice.kind === 'tmux_new' || choice.kind === 'herdr_new') {
      const want = showNameInput ? newName : ''
      if (want) {
        const errKey = newSessionNameErrorKey(choice.kind, want)
        if (errKey) {
          setLocalErr(t(errKey))
          return
        }
        const existing =
          choice.kind === 'tmux_new'
            ? [
                ...c.tmux_sessions.map((s) => s.name),
                ...found.running
                  .filter((r) => r.kind === 'tmux' && (r.tmux_socket ?? '') === (c.tmux_socket ?? ''))
                  .map((r) => r.name),
              ]
            : [...c.herdr_sessions.map((s) => s.name), ...found.running.filter((r) => r.kind === 'herdr').map((r) => r.name)]
        if (isDuplicateMuxName(choice.kind === 'tmux_new' ? 'tmux' : 'herdr', want, existing)) {
          setLocalErr(t('error.session_name_taken'))
          return
        }
        setLocalErr('')
        props.onClearError?.()
        const named: OpenChoice =
          choice.kind === 'tmux_new' && choice.listed_socket !== undefined
            ? { kind: choice.kind, name: want, listed_socket: choice.listed_socket }
            : { kind: choice.kind, name: want }
        setPicked(named)
        props.onPick(named)
        return
      }
    }
    setLocalErr('')
    props.onClearError?.()
    setPicked(choice)
    props.onPick(choice)
  }

  // meta: on the right of the name; sub: a line under it.
  const item = (
    choice: OpenChoice,
    icon: React.ReactNode,
    title: string,
    meta?: string,
    sub?: string,
    rowKey?: string,
    extra?: { badge?: string; ariaTitle?: string; onFocusKind?: () => void; onBlurKind?: () => void; contextCopyName?: string },
  ) => {
    const isLast = same(last, choice)
    const opening = props.busy && picked?.kind === choice.kind && (choice.kind === 'tmux_new' || choice.kind === 'herdr_new' || (picked.name ?? '') === (choice.name ?? ''))
    const right = opening ? t('hosts.connecting') : isLast ? [meta, t('picker.last')].filter(Boolean).join(' · ') : meta
    return (
      <li
        key={rowKey ?? choice.kind + ':' + (choice.name ?? '')}
        onContextMenu={
          extra?.contextCopyName
            ? (e) => {
                if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                e.preventDefault()
                e.stopPropagation()
                setCtxMenu({
                  label: title,
                  copyValue: extra.contextCopyName!,
                  onOpen: () => pickChoice(choice),
                  anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                  trigger: e.currentTarget.querySelector<HTMLElement>('.pick-item') ?? e.currentTarget,
                })
              }
            : undefined
        }
      >
        <button
          type="button"
          className={'pick-item' + (isLast ? ' last' : '')}
          disabled={props.busy}
          ref={isLast ? lastRef : undefined}
          aria-busy={opening || undefined}
          onMouseEnter={extra?.onFocusKind}
          onFocus={extra?.onFocusKind}
          onMouseLeave={extra?.onBlurKind}
          onBlur={extra?.onBlurKind}
          onClick={() => pickChoice(choice)}
        >
          <span className="pick-icon">{icon}</span>
          <span className="pick-main">
            <span className="pick-title-row">
              {extra?.ariaTitle ? (
                <>
                  <span className="sr-only">{extra.ariaTitle}</span>
                  <span className="pick-title mux-name" aria-hidden="true">{title}</span>
                </>
              ) : (
                <span className="pick-title mux-name">{title}</span>
              )}
              {extra?.badge && <span className="pick-rec-badge">{extra.badge}</span>}
            </span>
            {sub && <span className="pick-sub">{sub}</span>}
          </span>
          {right && <span className="pick-meta">{right}</span>}
        </button>
      </li>
    )
  }

  return (
    <Dialog
      title={t('picker.title', { name: host.name })}
      hideTitle
      initialFocus=".pick-item:not(:disabled)"
      returnFocus={props.returnFocus}
      onClose={props.onClose}
      className="picker"
    >
      <div className="pick-head">
        <div className="pick-head-text">
          <div className="pick-head-row">
            <h2>{t('picker.title', { name: host.name })}</h2>
            <AccessTierBadge
              ctx={tierCtx}
              mode="inline"
              expanded={tierOpen}
              onToggle={() => setTierOpen((o) => !o)}
            />
          </div>
          <span className="pick-target">
            {host.username}@{host.address}
            {host.port !== 22 ? ':' + host.port : ''}
          </span>
        </div>
        <button type="button" className="icon-btn" onClick={props.onClose} aria-label={t('common.cancel')} title={t('common.cancel')}>
          <X size={18} />
        </button>
      </div>
      {props.bannerError && (
        <p className="err pick-banner-err" role="alert">
          {props.bannerError}
        </p>
      )}
      {tierOpen && (
        <div className="pick-tier-panel">
          <AccessTierDetails
            ctx={tierCtx}
            onActionDone={() => setTierOpen(false)}
            onHostEdit={() => {
              props.onClose()
              navigate(`/hosts/${host.id}/edit`)
            }}
            onCheckHost={() => {
              props.onClose()
              navigate(`/hosts/${host.id}/edit?check=1`)
            }}
            onSwitchToKey={() => {
              props.onClose()
              navigate(`/hosts/${host.id}/edit?switchKey=1`)
            }}
            onInstallHerdr={() => {
              setTierOpen(false)
              setInstallHerdrOpen(true)
            }}
            onMuted={() => setHostHintsMuted(true)}
          />
        </div>
      )}
      <section className="pick-group" aria-labelledby="pick-new">
        <div className="pick-group-head">
          <h3 id="pick-new">{t('picker.new')}</h3>
          {canNameNew && (
            <button
              type="button"
              className="pick-name-toggle"
              aria-expanded={showNameInput}
              aria-controls={showNameInput ? 'pick-new-name-panel' : undefined}
              disabled={props.busy}
              onClick={toggleNameInput}
            >
              {t('picker.setName')}
              <ChevronDown size={13} className={'pick-name-chev' + (showNameInput ? ' is-open' : '')} aria-hidden="true" />
            </button>
          )}
        </div>
        {showNameInput && (
          <div id="pick-new-name-panel" className="pick-new-name">
            <label className="sr-only" htmlFor="pick-new-name-input">
              {t('picker.newName')}
            </label>
            <input
              ref={nameInputRef}
              id="pick-new-name-input"
              className="input"
              type="text"
              maxLength={256}
              autoComplete="off"
              spellCheck={false}
              disabled={props.busy}
              value={newName}
              placeholder={t('picker.newNamePlaceholder')}
              aria-invalid={!!nameErr || undefined}
              onChange={(e) => {
                setNewName(e.target.value)
                if (localErr) setLocalErr('')
                props.onClearError?.()
              }}
            />
            {nameErr && <p className="err">{nameErr}</p>}
            {!nameErr && nameFeedback.tmuxOnlyCompatible && (
              <p className="pick-name-warn">
                {nameFeedback.tmuxPreview
                  ? t('picker.nameTmuxOnlyWithPreview', { name: nameFeedback.tmuxPreview })
                  : t('picker.nameTmuxOnlyNotice')}
              </p>
            )}
            {tmuxSavePreview && <p className="hint">{t('sessionRename.willSaveAs', { name: tmuxSavePreview })}</p>}
            {!nameErr && !nameFeedback.tmuxOnlyCompatible && !tmuxSavePreview && nameFeedback.ruleHintKey && (
              <p className="hint">{t(nameFeedback.ruleHintKey)}</p>
            )}
          </div>
        )}
        <ul className="pick-list">
          {newOptions.map((opt) => {
            const badge = opt.recommendedForAgents ? t('picker.recommendedForAgents') : undefined
            if (opt.kind === 'herdr_new') {
              return item(
                { kind: 'herdr_new' },
                <Plus size={16} />,
                t('picker.herdrNewTitle'),
                undefined,
                t('picker.herdrNewHint'),
                undefined,
                {
                  badge,
                  ariaTitle: t('picker.herdrNew'),
                  onFocusKind: () => setNewFocusKind('herdr_new'),
                  onBlurKind: () => setNewFocusKind((cur) => (cur === 'herdr_new' ? null : cur)),
                },
              )
            }
            if (opt.kind === 'tmux_new') {
              return item(
                { kind: 'tmux_new', listed_socket: c.tmux_socket ?? '' },
                <Plus size={16} />,
                t('picker.tmuxNewTitle'),
                undefined,
                t('picker.tmuxNewHint'),
                undefined,
                {
                  badge,
                  ariaTitle: t('picker.tmuxNew'),
                  onFocusKind: () => setNewFocusKind('tmux_new'),
                  onBlurKind: () => setNewFocusKind((cur) => (cur === 'tmux_new' ? null : cur)),
                },
              )
            }
            return item(
              { kind: 'shell' },
              <SquareTerminal size={16} />,
              t('picker.shell'),
              undefined,
              t('picker.shellHint'),
              undefined,
              { ariaTitle: t('picker.shellNew') },
            )
          })}
        </ul>
        {showHerdrSuggest && (
          <div className={'pick-herdr-suggest' + (herdrSuggestOpen ? ' is-open' : '')}>
            <button
              type="button"
              className="pick-herdr-suggest-toggle"
              aria-expanded={herdrSuggestOpen}
              onClick={() => setHerdrSuggestOpen((o) => !o)}
            >
              <span className="pick-herdr-suggest-text">{t('picker.herdrSuggest')}</span>
              <ChevronDown size={15} className={'pick-herdr-suggest-chev' + (herdrSuggestOpen ? ' is-open' : '')} aria-hidden="true" />
            </button>
            {herdrSuggestOpen && (
              <div className="pick-herdr-suggest-body">
                <button
                  type="button"
                  className="btn btn-primary"
                  onClick={() => setInstallHerdrOpen(true)}
                >
                  <Download size={15} aria-hidden="true" />
                  {t('herdrInstall.btn')}
                </button>
                <div className="pick-herdr-suggest-acts">
                  <button type="button" className="link-btn" onClick={() => void muteForHost()}>
                    {t('access.act.muteHost')}
                  </button>
                </div>
              </div>
            )}
          </div>
        )}
      </section>
      {found.running.length > 0 && (
        <section className="pick-group" aria-labelledby="pick-running">
          <h3 id="pick-running">{t('picker.running')}</h3>
          <ul className="pick-list">
            {found.running.map((r) => {
              const runName = runningChoiceName(r)
              const what = runningChoiceLabel(r)
              const muxKind = r.kind === 'herdr' || r.kind === 'tmux' ? r.kind : null
              const when = relTime(r.created_at)
              const anotherChoice = openAnotherTabChoice(r)
              const mainTitle = r.title || runName || what
              return (
                <li
                  key={r.id}
                  className={anotherChoice ? 'pick-row-with-menu' : undefined}
                  onContextMenu={(e) => {
                    if (e.shiftKey || e.ctrlKey || e.metaKey || e.altKey) return
                    e.preventDefault()
                    e.stopPropagation()
                    setCtxMenu({
                      label: mainTitle,
                      copyValue: runName || mainTitle,
                      onOpen: () => navigate('/t/' + r.id),
                      anotherChoice,
                      anchor: new DOMRect(e.clientX, e.clientY, 0, 0),
                      trigger: e.currentTarget.querySelector<HTMLElement>('.pick-item') ?? e.currentTarget,
                    })
                  }}
                >
                  <button type="button" className="pick-item" disabled={props.busy} onClick={() => navigate('/t/' + r.id)}>
                    <span className="pick-icon">
                      <CornerDownRight size={16} />
                    </span>
                    <span className="pick-main">
                      <span className="pick-title-row is-nowrap">
                        <span className="pick-title mux-name">{mainTitle}</span>
                        {muxKind && (
                          <>
                            <span className="sr-only">, </span>
                            <MuxBadge kind={muxKind} size={12} className="session-opt-kind" />
                          </>
                        )}
                      </span>
                      {r.title && runName && runName !== r.title && (
                        <span className="pick-sub mux-name">{runName}</span>
                      )}
                    </span>
                    <span className="pick-meta">{when}</span>
                  </button>
                  {anotherChoice && (
                    <Menu
                      label={joinLabel(t('common.more'), r.title || what)}
                      items={() => [
                        {
                          label: t('picker.openAnotherTab'),
                          icon: <Plus size={16} />,
                          disabled: props.busy,
                          onSelect: () => pickChoice(anotherChoice),
                        },
                      ]}
                      button={(open, toggle) => (
                        <button
                          type="button"
                          className="icon-btn pick-row-menu"
                          disabled={props.busy}
                          aria-expanded={open}
                          aria-label={joinLabel(t('common.more'), r.title || what)}
                          title={t('common.more')}
                          onClick={toggle}
                        >
                          <MoreHorizontal size={16} />
                        </button>
                      )}
                    />
                  )}
                </li>
              )
            })}
          </ul>
        </section>
      )}
      {unopened.herdr.length > 0 && (
        <section className="pick-group" aria-labelledby="pick-herdr">
          <h3 id="pick-herdr">{t('picker.herdr')}</h3>
          <ul className="pick-list">
            {unopened.herdr.map((s) => {
              const isNamedDefault = s.default && !s.display_name && (!s.name || s.name.toLowerCase() === 'default')
              const title = sessionShortName({
                persistence: 'herdr',
                mux_session: isNamedDefault ? 'default' : s.name,
                display_name: s.display_name,
              })
              const sub = [s.default && !isNamedDefault ? t('picker.herdrDefault') : '', s.running ? '' : t('picker.herdrStopped')].filter(Boolean).join(' · ') || undefined
              return item(
                { kind: 'herdr', name: s.name },
                <MuxIcon kind="herdr" size={16} />,
                title,
                sub,
                s.display_name && s.display_name !== s.name ? s.name : undefined,
                undefined,
                { contextCopyName: s.name || title },
              )
            })}
          </ul>
        </section>
      )}
      {(c.tmux || c.unknown) && unopened.tmux.length > 0 && (
        <section className="pick-group" aria-labelledby="pick-tmux">
          <div className="pick-group-head">
            <h3 id="pick-tmux">{t('picker.tmux')}</h3>
            {unopened.tmux.length > PICKER_SEARCH_THRESHOLD && (
              <span className="pick-group-count">
                {tmuxFilter.trim()
                  ? t('picker.tmuxCountFiltered', { shown: tmuxPage.filteredTotal, total: tmuxPage.total })
                  : t('picker.tmuxCount', { n: tmuxPage.total })}
              </span>
            )}
          </div>
          {showTmuxSearch && (
            <label className="pick-search">
              <Search size={15} aria-hidden="true" />
              <input
                type="search"
                className="pick-search-input"
                value={tmuxFilter}
                placeholder={t('picker.searchTmux')}
                aria-label={t('picker.searchTmux')}
                disabled={props.busy}
                onChange={(e) => {
                  setTmuxFilter(e.target.value)
                  setTmuxLimit(PICKER_PAGE_SIZE)
                }}
              />
            </label>
          )}
          {tmuxPage.visible.length > 0 ? (
            <ul className="pick-list">
              {tmuxPage.visible.map((s, idx) =>
                item(
                  { kind: 'tmux', name: s.name, session_id: s.id, listed_socket: c.tmux_socket ?? '' },
                  <MuxIcon kind="tmux" size={16} />,
                  s.name,
                  t(s.windows === 1 ? 'picker.window' : 'picker.windows', { n: s.windows }) + (s.attached ? ' · ' + t('picker.attached') : ''),
                  undefined,
                  s.id ? 'tmux:' + s.id : 'tmux:' + s.name + ':' + idx,
                  { contextCopyName: s.name },
                ),
              )}
            </ul>
          ) : (
            <p className="hint pick-empty">{t('picker.noMatch')}</p>
          )}
          {tmuxPage.hasMore && (
            <button
              type="button"
              className="btn pick-more"
              disabled={props.busy}
              onClick={() => setTmuxLimit((n) => n + PICKER_PAGE_SIZE)}
            >
              {t('picker.showMore', { next: tmuxPage.nextStep, remaining: tmuxPage.remaining })}
            </button>
          )}
        </section>
      )}
      {c.unknown && <p className="hint">{t('picker.unknown')}</p>}
      {props.busy && (
        <p className="sr-only" role="status">
          {t('hosts.connecting')}
        </p>
      )}
      {installHerdrOpen && (
        <LazyDialogSlot
          reset={HerdrInstallDialog.reset}
          onError={(err) => {
            toast(errorText(err), true)
            setInstallHerdrOpen(false)
          }}
        >
          <HerdrInstallDialog
            hostId={host.id}
            hostName={host.name}
            auth={host.auth}
            hostTarget={`${host.username}@${host.address}`}
            expectedVersion={host.version}
            onInstalled={(st) => props.onHerdrInstalled?.(st)}
            onOpenHerdr={props.onOpenHerdr}
            onClose={() => setInstallHerdrOpen(false)}
          />
        </LazyDialogSlot>
      )}
      {ctxMenu && (
        <MenuLayer
          label={ctxMenu.label}
          heading={ctxMenu.label}
          anchor={ctxMenu.anchor}
          at="point"
          sheet={false}
          trigger={() => ctxMenu.trigger}
          items={[
            {
              label: t('hosts.open'),
              icon: <CornerDownRight size={16} />,
              disabled: props.busy,
              onSelect: ctxMenu.onOpen,
            },
            ctxMenu.anotherChoice
              ? {
                  label: t('picker.openAnotherTab'),
                  icon: <Plus size={16} />,
                  disabled: props.busy,
                  onSelect: () => pickChoice(ctxMenu.anotherChoice!),
                }
              : null,
            {
              label: t('common.copy'),
              icon: <Copy size={16} />,
              separator: true,
              onSelect: () => {
                void copyText(ctxMenu.copyValue).then((ok) => {
                  if (ok) toast(t('common.copied'))
                })
              },
            },
          ].filter(Boolean) as MenuItem[]}
          onClose={() => setCtxMenu(null)}
        />
      )}
    </Dialog>
  )
}
