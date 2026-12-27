import { useEffect, useRef, useState, type FormEvent } from 'react'
import { CornerDownRight, GitBranch, RotateCcw, TextCursorInput, TriangleAlert } from 'lucide-react'
import { api, ApiError, errorText, type SessionInfo } from '../api'
import { randomUUID } from '../lib/uuid'
import { t, type I18nKey } from '../i18n'
import { Dialog } from '../components/ui'
import { expectSession, readSessionsNow, renamedHerdr } from './agents'
import { isPaneOwnershipErrorCode } from './busyCode'
import {
  buildForkTmuxOpen,
  isPrePaneCreateStage,
  isPrePaneUnknownNewAgentError,
  isUncertainNewAgentError,
  newAgentRequestSig,
  reconcileUncertainNewAgent,
  shouldPreserveNewAgentKey,
  type NewAgentCheckResult,
  type UncertainNewAgentRef,
} from './newAgentPolicy'
import { formatRewindFiles, rewindDialogState, type RewindEditedFile, type RewindMode } from './rewindFiles'

// What the conversation page does to an agent's place rather than to its
// conversation: a copy of the conversation started in a workspace of its
// own (fork), and the names herdr shows (its workspace, tab, pane).

// Forking: of all of it, or of it up to the end of one turn (at: the next
// message the person typed, cut before; Claude Code's only). The copy is
// started as a new agent is (the gateway's apiNewAgent, fork): in the
// folder the conversation began in, its first message waiting in its
// composer (not on the agent's command line, where it could be taken for
// one of its options).
// A Codex's copy up to before the person's message at: how many of their
// messages from it on its transcript goes back over, its words, whether
// another begins alike, whether it can be taken whole to the page's input.
export type CodexRewind = { back: number; text: string; alike: boolean; clear: boolean; images?: number; at: string }

export function ForkDialog({
  sessionId,
  hostId,
  kind,
  source,
  at,
  rewind,
  rewindNow,
  dir,
  name,
  check,
  onDone,
  onViewList,
  onClose,
}: {
  sessionId: string
  hostId: number
  kind: 'claude' | 'codex'
  source: string
  at?: string
  rewind?: CodexRewind // (a Codex's copy, rewound to before the person's message back-th from the last, its words text)
  rewindNow?: () => CodexRewind | undefined // (asked again as it is sent: the conversation may have gone on meanwhile)
  dir: string
  name: string
  check?: () => string // (asked again as it is sent: why not now, or '')
  onDone: (pane: string, first: string, opened?: SessionInfo, rewound?: boolean, named?: boolean, rw?: CodexRewind, rewoundCleared?: boolean) => void // (rw: as counted when sent) // (opened: from a tmux session, the terminal opened on the copy's own; rewound: false where a Codex's rewind was not seen to end there)
  onViewList?: () => void
  onClose: () => void
}) {
  const [label, setLabel] = useState(() => t('fork.defaultName', { name }).slice(0, 40))
  // (A Codex's copy up to a turn: the message after it, put back here to change and send.)
  const [first, setFirst] = useState(() => (rewind?.clear ? rewind.text : ''))
  const [busy, setBusy] = useState(false)
  const [checkingUncertain, setCheckingUncertain] = useState(false)
  const [uncertainRec, setUncertainRec] = useState<UncertainNewAgentRef | null>(null)
  const [dupConfirmRec, setDupConfirmRec] = useState<UncertainNewAgentRef | null>(null)
  const [error, setError] = useState('')
  const mountedRef = useRef(true)
  const lastRwRef = useRef<CodexRewind | undefined>(undefined)
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])
  // (One key for one thing asked: said again unchanged, the same copy.)
  const keyFor = useState(() => ({ sig: '', key: '' }))[0]
  const keyOf = (sig: string) => {
    if (keyFor.sig !== sig) {
      keyFor.sig = sig
      keyFor.key = randomUUID()
    }
    return keyFor.key
  }
  const applyDefiniteError = (err: { code: string; message: string; extra: Record<string, unknown> }) => {
    if (err.code === 'no_session') setError(t('fork.noSession'))
    else if (err.code === 'bad_message') setError(t('fork.badMessage'))
    else if (err.code === 'ssh_channels_busy' || err.code === 'herdr_busy') setError(t('newAgent.sshBusy'))
    else if (err.code === 'start_failed') {
      if (typeof err.extra.closed === 'boolean') keyFor.sig = ''
      setError(t('newAgent.failed', { why: err.message }) + (err.extra.closed === false ? ' ' + t('newAgent.notClosed') : ''))
    } else if (err.code === 'busy' || err.code === 'in_progress') setError(t('newAgent.busy'))
    else if (err.code === 'gone') setError(t('newAgent.paneGone'))
    else if (err.code === 'unknown' || err.code === 'uncertain') setError(t('newAgent.unknown') + (typeof err.extra.workspace === 'string' && err.extra.workspace ? ' ' + t('newAgent.which', { w: err.extra.workspace }) : ''))
    else setError(errorText(new ApiError(0, err.code, err.message, err.extra)))
  }
  const finishFork = async (
    r: { pane?: string; tmux?: string; tmux_session_id?: string; tmux_socket?: string; rewound?: boolean; rewound_cleared?: boolean; named?: boolean },
    rw?: CodexRewind,
    opts?: { fromCheck?: boolean; fromDupCheck?: boolean },
  ) => {
    setUncertainRec(null)
    setDupConfirmRec(null)
    // The message still waits in the copy's own input: not put in the page's a
    // second time. Words changed in this dialog are the user's and are kept.
    const leftInTerm = !!rw && r.rewound_cleared === false && first.trim() === (rewind?.text ?? '').trim()
    const said = opts?.fromDupCheck || leftInTerm ? '' : first.trim()
    if (r.tmux) {
      // (From a tmux session: the copy in a tmux session of its own, a terminal opened on it here — as a new agent's.)
      let opened: SessionInfo
      try {
        opened = await api<SessionInfo>('POST', '/api/sessions', {
          host_id: hostId,
          cols: 160,
          rows: 50,
          open: buildForkTmuxOpen({ tmux: r.tmux, tmux_session_id: r.tmux_session_id, tmux_socket: r.tmux_socket }, !!opts?.fromCheck),
        })
      } catch (e) {
        setError(t('newAgent.tmuxNotOpened', { name: r.tmux, why: errorText(e) }))
        setBusy(false)
        setCheckingUncertain(false)
        return
      }
      onDone('', said, opened, r.rewound, r.named, rw, r.rewound_cleared)
      return
    }
    onDone(r.pane ?? '', said, undefined, r.rewound, r.named, rw, r.rewound_cleared)
  }
  const recheckUncertain = async (rec: UncertainNewAgentRef, fromDup = false) => {
    if (busy || !rec.key) return
    setBusy(true)
    setCheckingUncertain(true)
    setError('')
    try {
      const reconciled = await reconcileUncertainNewAgent({
        maxAttempts: 2,
        delayMs: 800,
        isAlive: () => mountedRef.current,
        check: () =>
          api<NewAgentCheckResult>(
            'POST',
            `/api/sessions/${rec.sessionId}/agents/check`,
            { key: rec.key },
            { timeoutMs: rewind ? 35000 : 12000 },
          ),
      })
      if (!mountedRef.current) return
      if (reconciled.outcome === 'found') {
        await finishFork(reconciled.result, fromDup ? undefined : lastRwRef.current, { fromCheck: true, fromDupCheck: fromDup })
        return
      }
      if (reconciled.outcome === 'gone') {
        keyFor.sig = ''
        setUncertainRec(null)
        setDupConfirmRec(null)
        setError(t('newAgent.paneGone'))
        return
      }
      if (reconciled.outcome === 'failed') {
        if (!shouldPreserveNewAgentKey({ code: reconciled.error, extra: reconciled.extra })) {
          keyFor.sig = ''
        }
        setUncertainRec(null)
        setDupConfirmRec(null)
        applyDefiniteError({ code: reconciled.error, message: reconciled.message, extra: reconciled.extra ?? {} })
      } else if (fromDup) {
        setDupConfirmRec(rec)
        setUncertainRec(null)
        setError(t('newAgent.unknown') + (rec.workspace ? ' ' + t('newAgent.which', { w: rec.workspace }) : ''))
      } else {
        setDupConfirmRec(null)
        setUncertainRec(rec)
        setError(t('newAgent.unknown') + (rec.workspace ? ' ' + t('newAgent.which', { w: rec.workspace }) : ''))
      }
    } finally {
      if (mountedRef.current) {
        setCheckingUncertain(false)
        setBusy(false)
      }
    }
  }
  const startFork = async (opts?: { confirmDuplicate?: boolean }) => {
    if (busy) return
    const no = check?.()
    if (no) return setError(no)
    const confirmDuplicate = Boolean(opts?.confirmDuplicate || uncertainRec?.noPane)
    if (confirmDuplicate) {
      keyFor.sig = ''
    }
    setDupConfirmRec(null)
    setUncertainRec(null)
    setBusy(true)
    setError('')
    // (Counted again now: a turn gone on meanwhile moves where it goes back to — review fork2-8.)
    const rw = rewind ? rewindNow?.() : undefined
    if (rewind && !rw) {
      setError(t('fork.atGone'))
      setBusy(false)
      return
    }
    lastRwRef.current = rw
    const body = {
      dir,
      kind,
      label: label.trim(),
      resume: source,
      fork: true,
      at: at ?? '',
      ...(rw ? { back: rw.back, at_text: rw.text, clear: rw.clear, at_images: rw.images ?? 0 } : {}),
      ...(confirmDuplicate ? { confirm_duplicate: true } : {}),
    }
    const reqKey = keyOf(newAgentRequestSig(body))
    try {
      const r = await api<{ pane?: string; tmux?: string; tmux_session_id?: string; tmux_socket?: string; rewound?: boolean; rewound_cleared?: boolean; named?: boolean }>('POST', `/api/sessions/${sessionId}/agents`, { ...body, key: reqKey }, { timeoutMs: 90000 })
      await finishFork(r, rw)
    } catch (err) {
      if (err instanceof ApiError && err.code === 'recent_uncertain') {
        keyFor.sig = ''
        const prevKey = typeof err.extra.key === 'string' ? err.extra.key : ''
        const prevWorkspace = typeof err.extra.workspace === 'string' ? err.extra.workspace : ''
        const prevPane = typeof err.extra.pane === 'string' ? err.extra.pane.trim() : ''
        const prevStage = typeof err.extra.stage === 'string' ? err.extra.stage : ''
        setDupConfirmRec({
          sessionId,
          dir,
          kind,
          key: prevKey,
          workspace: prevWorkspace || undefined,
          pane: prevPane || undefined,
          stage: prevStage || undefined,
          noPane: !prevPane && isPrePaneCreateStage(prevStage),
        })
        setError('')
        setBusy(false)
        return
      }
      const errCode = err instanceof ApiError ? err.code : undefined
      const uncertain = isUncertainNewAgentError(errCode)
      if (!shouldPreserveNewAgentKey(err instanceof ApiError ? err : undefined)) {
        keyFor.sig = ''
      }
      if (!uncertain) {
        if (err instanceof ApiError) {
          applyDefiniteError(err)
        } else {
          setError(errorText(err))
        }
        setBusy(false)
        return
      }

      const errWorkspace = err instanceof ApiError && typeof err.extra.workspace === 'string' ? err.extra.workspace : ''
      const errPane = err instanceof ApiError && typeof err.extra.pane === 'string' ? err.extra.pane.trim() : ''
      const errStage = err instanceof ApiError && typeof err.extra.stage === 'string' ? err.extra.stage : ''
      if (isPrePaneUnknownNewAgentError(err instanceof ApiError ? err : undefined)) {
        setUncertainRec({
          sessionId,
          dir,
          kind,
          key: reqKey,
          workspace: errWorkspace || undefined,
          stage: errStage || undefined,
          noPane: true,
        })
        setError(t('newAgent.herdrCreateTimeout') + (errWorkspace ? ' ' + t('newAgent.which', { w: errWorkspace }) : ''))
        setBusy(false)
        return
      }
      setCheckingUncertain(true)
      const reconciled = await reconcileUncertainNewAgent({
        maxAttempts: 4,
        delayMs: 1200,
        isAlive: () => mountedRef.current,
        check: () =>
          api<NewAgentCheckResult>(
            'POST',
            `/api/sessions/${sessionId}/agents/check`,
            { key: reqKey },
            { timeoutMs: rw ? 35000 : 12000 },
          ),
      })
      if (!mountedRef.current) return
      setCheckingUncertain(false)

      if (reconciled.outcome === 'found') {
        await finishFork(reconciled.result, rw, { fromCheck: true })
        return
      }
      if (reconciled.outcome === 'gone') {
        keyFor.sig = ''
        setUncertainRec(null)
        setDupConfirmRec(null)
        setError(t('newAgent.paneGone'))
        setBusy(false)
        return
      }
      if (reconciled.outcome === 'failed') {
        if (!shouldPreserveNewAgentKey({ code: reconciled.error, extra: reconciled.extra })) {
          keyFor.sig = ''
        }
        applyDefiniteError({ code: reconciled.error, message: reconciled.message, extra: reconciled.extra ?? {} })
        setBusy(false)
        return
      }

      // Preserve keyFor.sig / reqKey while still uncertain so clicking Fork
      // again sends the same idempotency key and replays the original result.
      setUncertainRec({
        sessionId,
        dir,
        kind,
        key: reqKey,
        workspace: errWorkspace || undefined,
        pane: errPane || undefined,
      })
      if (err instanceof ApiError && err.code === 'unknown' && /herdr/i.test(err.message)) {
        setError(t('newAgent.herdrNoAnswer') + (errWorkspace ? ' ' + t('newAgent.which', { w: errWorkspace }) : ''))
      } else {
        setError(t('newAgent.unknown') + (errWorkspace ? ' ' + t('newAgent.which', { w: errWorkspace }) : ''))
      }
      setBusy(false)
    }
  }
  const submit = (e?: FormEvent) => {
    e?.preventDefault()
    void startFork()
  }
  const viewList = () => {
    setDupConfirmRec(null)
    if (onViewList) onViewList()
    else onClose()
  }
  const close = () => !busy && onClose()
  return (
    <Dialog title={t(at || rewind ? 'fork.titleAt' : 'fork.title')} onClose={close} busy={busy} icon={<GitBranch size={18} />}>
      <form className="form" onSubmit={submit}>
        <p className="lead">{t(rewind ? 'fork.bodyAtCodex' : at ? 'fork.bodyAt' : 'fork.body')}</p>
        <p className="hint">{t('fork.shared')}</p>
        <label className="field">
          <span>{t('newAgent.label')}</span>
          <input className="input" value={label} maxLength={40} autoComplete="off" onChange={(e) => setLabel(e.target.value)} />
        </label>
        <label className="field">
          <span>{t('fork.first')}</span>
          <textarea className="input" rows={3} value={first} placeholder={t('fork.firstHint')} onChange={(e) => setFirst(e.target.value)} />
        </label>
        {dupConfirmRec && (
          <div className="new-agent-uncertain-box" role="alert">
            <p>{error || t('newAgent.dupWarn')}</p>
            <div className="new-agent-uncertain-acts">
              {dupConfirmRec.key && !dupConfirmRec.noPane && (
                <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void recheckUncertain(dupConfirmRec, true)}>
                  {t('newAgent.checkAgain')}
                </button>
              )}
              <button type="button" className="btn btn-sm" disabled={busy} onClick={viewList}>
                {t('newAgent.viewList')}
              </button>
              <button
                type="button"
                className="btn btn-sm btn-primary"
                disabled={busy}
                onClick={() => void startFork({ confirmDuplicate: true })}
              >
                {t('newAgent.startAnyway')}
              </button>
            </div>
          </div>
        )}
        {error && !dupConfirmRec && (
          uncertainRec ? (
            <div className="new-agent-uncertain-box" role="alert">
              <p>{error}</p>
              <div className="new-agent-uncertain-acts">
                {uncertainRec.noPane ? (
                  <>
                    <button type="button" className="btn btn-sm btn-primary" disabled={busy} onClick={() => void startFork({ confirmDuplicate: true })}>
                      {t('common.retry')}
                    </button>
                    <button type="button" className="btn btn-sm" disabled={busy} onClick={viewList}>
                      {t('newAgent.viewList')}
                    </button>
                  </>
                ) : (
                  <>
                    <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void recheckUncertain(uncertainRec)}>
                      {t('newAgent.checkAgain')}
                    </button>
                    <button type="button" className="btn btn-sm btn-primary" disabled={busy} onClick={viewList}>
                      {t('newAgent.viewList')}
                    </button>
                  </>
                )}
              </div>
            </div>
          ) : (
            <p className="err" role="alert">{error}</p>
          )
        )}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {t(checkingUncertain ? 'newAgent.checking' : busy ? 'fork.busy' : 'fork.confirm')}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

// The names herdr shows: its workspace's and its tab's (a name each must
// have), the pane's own (none: herdr's own again). Only what was changed is
// sent, each by the id it had when this was opened.
export type RenameTarget = {
  sessionId: string
  ws: { id: string; label: string }
  tab?: { id: string; label: string }
  pane: { id: string; label: string }
}

export function RenameDialog({ target, onClose }: { target: RenameTarget; onClose: () => void }) {
  const [ws, setWs] = useState(target.ws.label === '~' ? '' : target.ws.label)
  const [tab, setTab] = useState(target.tab?.label ?? '')
  const [pane, setPane] = useState(target.pane.label)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const clean = (s: string) => s.replace(/\s+/g, ' ').trim()
  const changes: { action: string; target: string; label: string }[] = []
  if (clean(ws) !== clean(target.ws.label === '~' ? '' : target.ws.label)) changes.push({ action: 'rename_workspace', target: target.ws.id, label: clean(ws) })
  if (target.tab && clean(tab) !== clean(target.tab.label)) changes.push({ action: 'rename_tab', target: target.tab.id, label: clean(tab) })
  if (clean(pane) !== clean(target.pane.label)) changes.push({ action: 'rename_pane', target: target.pane.id, label: clean(pane) })
  // (A name required only of what is changed: a pane named alone, its
  // workspace's unnamed as it was — review585-12.)
  const ready = changes.length > 0 && changes.every((c) => c.action === 'rename_pane' || !!c.label)
  const submit = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!ready || busy) return
    setBusy(true)
    setError('')
    // (One after another: herdr answers one request per connection, and a
    // name taken is not undone if a later one fails — what failed is said.)
    const show = (done: typeof changes) => {
      const got = (action: string) => done.find((c) => c.action === action)?.label
      const w = got('rename_workspace'), tb = got('rename_tab'), p = got('rename_pane')
      if (w === undefined && tb === undefined && p === undefined) return
      // (The names given, shown at once in the list and the title: herdr's own list says them a few seconds later.)
      expectSession(
        target.sessionId,
        (s) => renamedHerdr(s, w !== undefined ? { id: target.ws.id, label: w } : undefined, tb !== undefined && target.tab ? { id: target.tab.id, label: tb } : undefined, p !== undefined ? { id: target.pane.id, label: p } : undefined),
        (s) =>
          s.meta?.t === 'herdr' &&
          s.meta.workspaces.some((x) => x.id === target.ws.id && (w === undefined || x.label === w) && x.agents.some((a) => a.pane_id === target.pane.id && (p === undefined || (a.label ?? '') === p) && (tb === undefined || a.tab_label === tb))),
      )
    }
    const done: typeof changes = []
    for (const c of changes) {
      try {
        await api('POST', `/api/sessions/${target.sessionId}/herdr`, c)
        done.push(c)
      } catch (err) {
        show(done) // (what was named before it failed: so named)
        setError(t('rename.failed', { what: t(`rename.${c.action}` as 'rename.rename_workspace'), why: err instanceof ApiError && err.code === 'herdr_busy' ? t('herdr.busy') : errorText(err) }))
        setBusy(false)
        return
      }
    }
    show(done)
    onClose()
  }
  const close = () => !busy && onClose()
  return (
    <Dialog title={t('rename.title')} onClose={close} icon={<TextCursorInput size={18} />}>
      <form className="form" onSubmit={submit}>
        <label className="field">
          <span>{t('rename.workspace')}</span>
          <input className="input" value={ws} maxLength={40} autoFocus autoComplete="off" onChange={(e) => setWs(e.target.value)} />
        </label>
        {target.tab && (
          <label className="field">
            <span>{t('rename.tab')}</span>
            <input className="input" value={tab} maxLength={40} autoComplete="off" onChange={(e) => setTab(e.target.value)} />
          </label>
        )}
        <label className="field">
          <span>{t('rename.pane')}</span>
          <input className="input" value={pane} maxLength={40} autoComplete="off" placeholder={t('rename.paneHint')} onChange={(e) => setPane(e.target.value)} />
        </label>
        <p className="hint">{t('rename.hint')}</p>
        {error && <p className="err">{error}</p>}
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={close} disabled={busy}>
            {t('common.cancel')}
          </button>
          <button type="submit" className="btn btn-primary" disabled={busy || !ready}>
            {t('rename.confirm')}
          </button>
        </div>
      </form>
    </Dialog>
  )
}

// Linking an agent under another by hand, where Corral did not see the one start the other (doc item 47, 11-25: a
// subagent started by a shell script Corral will not read as surely starting it). The gateway checks both panes are
// still who they were and refuses a cycle; a link made so is kept as the person's (source "manual").
export interface LinkPane {
  key: string
  title: string
  where: string
  pane: string
  term: string
  session: string
}
export function LinkParentDialog({ sessionId, child, parents, onClose, onLinked }: { sessionId: string; child: LinkPane; parents: LinkPane[]; onClose: () => void; onLinked: (parent: LinkPane) => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const pick = async (p: LinkPane) => {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      await api('POST', `/api/sessions/${encodeURIComponent(sessionId)}/herdr/lineage`, {
        action: 'link',
        child_pane: child.pane,
        child_term_id: child.term,
        child_session: child.session,
        parent_pane: p.pane,
        parent_term_id: p.term,
        parent_session: p.session,
      })
      onLinked(p)
      onClose()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Dialog title={t('convo.lineage.linkTitle', { name: child.title })} onClose={onClose} busy={busy} sub={t('convo.lineage.linkSub')}>
      {parents.length === 0 ? (
        <p className="hint">{t('convo.lineage.linkNone')}</p>
      ) : (
        <ul className="pick-list">
          {parents.map((p) => (
            <li key={p.key}>
              <button type="button" className="pick-item" disabled={busy} onClick={() => void pick(p)}>
                <span className="pick-icon">
                  <CornerDownRight size={16} />
                </span>
                <span className="pick-main">
                  <span className="pick-title">{p.title}</span>
                  {p.where && p.where !== p.title && <span className="pick-sub">{p.where}</span>}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {error && (
        <p className="err" role="alert">
          {error}
        </p>
      )}
    </Dialog>
  )
}

export interface RewindTarget {
  sessionId: string
  hostId: number
  draftKey: string
  pane: string
  terminalId?: string
  pid: number
  start: number
  session: string
  messageId: string
  text: string
  files?: RewindEditedFile[]
}

const REWIND_ERR_KEYS: Record<string, I18nKey> = {
  terminal_changed: 'rewind.err.terminal_changed',
  pane_moved: 'rewind.err.pane_moved',
  check_failed: 'rewind.err.check_failed',
  pane_not_in_session: 'rewind.err.pane_not_in_session',
  process_changed: 'rewind.err.process_changed',
  session_changed: 'rewind.err.session_changed',
  not_in_front: 'rewind.err.not_in_front',
  agent_busy: 'rewind.err.agent_busy',
  input_not_empty: 'rewind.err.input_not_empty',
  ambiguous_message: 'rewind.err.ambiguous_message',
  message_not_found: 'rewind.err.message_not_found',
  message_too_long: 'rewind.err.message_too_long',
  message_text_unavailable: 'rewind.err.message_text_unavailable',
  not_ready: 'rewind.notReady',
  picker_not_opened: 'rewind.err.picker_not_opened',
  target_mismatch: 'rewind.err.target_mismatch',
  confirm_mismatch: 'rewind.err.confirm_mismatch',
  code_mismatch: 'rewind.err.code_mismatch',
  no_code_changes: 'rewind.err.no_code_changes',
  option_not_found: 'rewind.err.option_not_found',
  panel_not_closed: 'rewind.err.panel_not_closed',
  rewind_uncertain: 'rewind.err.rewind_uncertain',
  busy: 'rewind.err.busy',
  unsupported: 'rewind.err.unsupported',
}

export function RewindDialog({
  target,
  hasDraft,
  onDone,
  onRefresh,
  onClose,
}: {
  target: RewindTarget
  hasDraft?: boolean
  onDone: (text: string, warning: string | undefined, restoredFiles: number | undefined, images: string[] | undefined, missingImages: number | undefined, origin: RewindTarget) => void
  onRefresh: () => void
  onClose: () => void
}) {
  const [mode, setMode] = useState<RewindMode>('conversation')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const onDoneRef = useRef(onDone)
  onDoneRef.current = onDone
  const files = target.files ?? []
  const state = rewindDialogState(mode, files.length)
  const fileSummary = formatRewindFiles(files)
  const submit = async (e?: FormEvent) => {
    e?.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    const pinned = target
    const restoreCode = state.mode === 'code'
    const body: Record<string, unknown> = {
      pane: pinned.pane,
      terminal_id: pinned.terminalId ?? '',
      pid: pinned.pid,
      start: pinned.start,
      session: pinned.session,
      message_id: pinned.messageId,
    }
    if (restoreCode) {
      body.restore_code = true
      body.files = files.map((f) => f.path)
    }
    try {
      const r = await api<{ ok: boolean; text?: string; images?: string[]; missing_images?: number; warning?: string; restored_code?: boolean }>(
        'POST',
        `/api/sessions/${encodeURIComponent(pinned.sessionId)}/conversation/rewind`,
        body,
        { timeoutMs: 60000 },
      )
      onDoneRef.current(r.text ?? pinned.text, r.warning, restoreCode ? files.length : 0, r.images, r.missing_images, pinned)
    } catch (err) {
      if (err instanceof ApiError) {
        if (isPaneOwnershipErrorCode(err.code)) {
          onRefresh()
          readSessionsNow()
        } else if (err.code === 'terminal_changed' || err.code === 'process_changed' || err.code === 'session_changed') {
          onRefresh()
        }
        const key = Object.hasOwn(REWIND_ERR_KEYS, err.code) ? REWIND_ERR_KEYS[err.code] : undefined
        setError(key ? t(key) : errorText(err))
      } else {
        setError(errorText(err))
      }
      setBusy(false)
    }
  }
  const close = () => !busy && onClose()
  return (
    <Dialog
      title={t('rewind.confirmTitle')}
      onClose={close}
      busy={busy}
      icon={state.danger ? <TriangleAlert size={18} /> : <RotateCcw size={18} />}
      tone={state.danger ? 'danger' : undefined}
    >
      <form className="form" onSubmit={submit}>
        {state.hasCodeOption && (
          <div className="seg" role="radiogroup" aria-label={t('rewind.modeLabel')}>
            <button
              type="button"
              role="radio"
              aria-checked={state.mode === 'conversation'}
              aria-pressed={state.mode === 'conversation'}
              disabled={busy}
              onClick={() => {
                setMode('conversation')
                setError('')
              }}
            >
              {t('rewind.modeConversation')}
            </button>
            <button
              type="button"
              role="radio"
              aria-checked={state.mode === 'code'}
              aria-pressed={state.mode === 'code'}
              disabled={busy}
              onClick={() => {
                setMode('code')
                setError('')
              }}
            >
              {t('rewind.modeCode')}
            </button>
          </div>
        )}
        <p className="lead">{t(state.bodyKey)}</p>
        {hasDraft && <p className="hint">{t('rewind.draftReplaceNote')}</p>}
        {state.mode === 'code' && fileSummary.total > 0 && (
          <div className="rewind-files">
            <div className="rewind-files-label">{t('rewind.filesLabel', { n: fileSummary.total })}</div>
            <ul className="rewind-files-list">
              {fileSummary.shown.map((f) => (
                <li key={f.path} className="rewind-file" title={f.path}>
                  {f.label}
                </li>
              ))}
              {fileSummary.more > 0 && (
                <li className="rewind-file is-more">{t('rewind.filesMore', { n: fileSummary.more })}</li>
              )}
            </ul>
          </div>
        )}
        {error && (
          <p className="err" role="alert">
            {error}
          </p>
        )}
        <div className="dialog-actions">
          <button type="button" className="btn btn-ghost" disabled={busy} onClick={close}>
            {t('common.cancel')}
          </button>
          <button type="submit" className={'btn ' + (state.danger ? 'btn-danger' : 'btn-primary')} disabled={busy}>
            {t(busy ? 'rewind.busy' : state.confirmKey)}
          </button>
        </div>
      </form>
    </Dialog>
  )
}
