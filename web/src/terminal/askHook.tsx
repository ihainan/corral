// Claude Code's question hook on a host (internal/askhook, web/askhook.go):
// Claude Code holds a question back from its log till it is answered, so a
// card drawn while it waits has only the screen; with the hook in its
// settings it writes the question at once. Offered on such a card and on the
// host's page; written only once the person confirms, the file named and
// what goes into it shown.
import { useEffect, useState } from 'react'
import { BellRing } from 'lucide-react'
import { api, ApiError, errorText } from '../api'
import { t, type I18nKey } from '../i18n'
import { Dialog, useToast } from '../components/ui'
import { InfoTipButton } from '../components/SettingsControls'
import { ASK_HOOK_NO_NEED_VERSION, askHookRowState, asksFromScreen, hintOf, type AskHookInfo } from './askHookLogic'

export { ASK_HOOK_NO_NEED_VERSION, askHookRowState, asksFromScreen, hintOf, type AskHookInfo }

// Which of the two hooks of the file: the question hook, or the bell.
type HookName = 'ask' | 'bell'
const stateOf = (info: AskHookInfo, hook: HookName) => (hook === 'bell' ? info.bell?.state : info.state)

// (A reading per host shared by the cards shown within half a minute; the
// gateway keeps its own for five. The host's page reads afresh. review535-4)
const reads = new Map<number, { at: number; p: Promise<AskHookInfo> }>()
const readFor = 30_000

export function readAskHook(hostId: number, fresh = false): Promise<AskHookInfo> {
  const r = reads.get(hostId)
  if (r && !fresh && Date.now() - r.at < readFor) return r.p
  const p = api<AskHookInfo>('GET', `/api/hosts/${hostId}/ask-hook` + (fresh ? '?fresh=1' : ''))
  p.catch(() => reads.delete(hostId))
  reads.set(hostId, { at: Date.now(), p })
  return p
}

// (What a host's file says, told to every row of it shown: one hook
// changed, the other's row has the file as it is now — review585-13.)
const told = new Map<number, Set<(i: AskHookInfo) => void>>()
// (A reading begun before the last change told is not shown after it — review588-8.)
const changes = new Map<number, number>()

function useAskHook(hostId: number, fresh = false) {
  const [info, setInfo] = useState<AskHookInfo | null>(null)
  const [failed, setFailed] = useState<ApiError | Error | null>(null)
  useEffect(() => {
    let live = true
    const at = changes.get(hostId) ?? 0
    readAskHook(hostId, fresh).then(
      (i) => live && (changes.get(hostId) ?? 0) === at && setInfo(i),
      (e) => live && (changes.get(hostId) ?? 0) === at && setFailed(e),
    )
    const hear = (i: AskHookInfo) => {
      setInfo(i)
      setFailed(null)
    }
    const all = told.get(hostId) ?? new Set()
    all.add(hear)
    told.set(hostId, all)
    return () => {
      live = false
      all.delete(hear)
    }
  }, [hostId, fresh])
  const set = (i: AskHookInfo) => {
    changes.set(hostId, (changes.get(hostId) ?? 0) + 1)
    reads.set(hostId, { at: Date.now(), p: Promise.resolve(i) })
    for (const hear of told.get(hostId) ?? []) hear(i)
  }
  return { info, failed, set }
}

const cannotText = (c: NonNullable<AskHookInfo['cannot']>) => t(('askHook.cannot.' + c) as I18nKey)

// AskHookConfirm: turning it on or off, the file and what goes in shown.
// The file is written only if it is still as it was read (seen); else it is
// read again and shown, to be confirmed again.
// onInfo: what the file says now, read again after a refusal or a doubt
// (the page and this dialog then show that — review535-5); onDone only once
// the file is read back as asked (review535-6).
function AskHookConfirm({ hostId, hostName, info, on, hook = 'ask', onDone, onInfo, onClose }: { hostId: number; hostName: string; info: AskHookInfo; on: boolean; hook?: HookName; onDone: (i: AskHookInfo) => void; onInfo: (i: AskHookInfo) => void; onClose: () => void }) {
  const k = hook === 'bell' ? 'bellHook' : 'askHook'
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const close = () => !busy && onClose()
  const again = async () => {
    // (Not shown if a change was told meanwhile: what it says is newer — review590-4.)
    const at = changes.get(hostId) ?? 0
    const fresh = await readAskHook(hostId, true).catch(() => null)
    if (fresh && (changes.get(hostId) ?? 0) === at) onInfo(fresh)
    return fresh
  }
  const go = async () => {
    setBusy(true)
    setError('')
    try {
      const i = await api<AskHookInfo>('POST', `/api/hosts/${hostId}/ask-hook`, { on, seen: info.seen, hook })
      // (Said done only once the file reads back as asked: on, or off — not
      // a file that can no longer be read — review537-4.)
      const st = stateOf(i, hook)
      if (on ? st !== 'on' : st !== 'off' && st !== 'on-own') {
        onInfo(i)
        setError(t('askHook.notAsAsked'))
        setBusy(false)
        return
      }
      onDone(i)
      onClose()
    } catch (e) {
      const code = e instanceof ApiError ? e.code : ''
      if (code === 'changed') {
        setError(t((await again()) ? 'askHook.changed' : 'askHook.changedUnread'))
      } else if (code === 'uncertain') {
        void again()
        setError(t('askHook.uncertain'))
      } else if (code === 'cannot') {
        const now = (e as ApiError).extra?.info as AskHookInfo | undefined
        if (now) onInfo(now)
        setError(t('askHook.cannotNow'))
      } else if (code === 'write_failed') {
        setError(t('askHook.failed'))
      } else if (code === 'no_connection') {
        setError(t('askHook.state.noConnection'))
      } else if (code === 'busy') {
        setError(t('askHook.busy'))
      } else {
        setError(errorText(e))
      }
      setBusy(false)
    }
  }
  return (
    <Dialog title={t(on ? `${k}.confirmTitle` : `${k}.offTitle`, { host: hostName })} onClose={close} busy={busy} icon={<BellRing size={18} />}>
      <p className="lead">{t(on ? `${k}.confirmBody` : 'askHook.offBody', { file: info.file })}</p>
      {on && <pre className="ask-hook-snippet">{hook === 'bell' ? info.bell?.snippet : info.snippet}</pre>}
      <p className="hint">{t('askHook.confirmRace')}</p>
      {error && <p className="err" role="alert">{error}</p>}
      <div className="dialog-actions">
        <button className="btn" onClick={close} disabled={busy}>{t('common.cancel')}</button>
        <button className={'btn ' + (on ? 'btn-primary' : 'btn-danger')} disabled={busy} onClick={() => void go()}>
          {t(on ? 'askHook.confirm' : 'askHook.off')}
        </button>
      </div>
    </Dialog>
  )
}

// What to add by hand, where the gateway does not write the file.
function Snippet({ info }: { info: AskHookInfo }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" className="link-btn" aria-expanded={open} onClick={() => setOpen(!open)}>
        {t(open ? 'askHook.hideSnippet' : 'askHook.showSnippet')}
      </button>
      {open && <pre className="ask-hook-snippet">{info.snippet}</pre>}
    </>
  )
}

// AskHookHint: on a card of Claude Code's drawn from the screen, why it may
// be short of the question, and the way to have it whole from the next one.
// Nothing where it is on (the question was asked before it), or the host's
// file cannot be read now.
export function AskHookHint({ hostId, hostName }: { hostId: number; hostName: string }) {
  const toast = useToast()
  const { info, set } = useAskHook(hostId)
  const [confirming, setConfirming] = useState(false)
  const kind = hintOf(info)
  if (!info || kind === 'none') return null
  if (kind === 'blocked') return <p className="convo-ask-unread">{t('askHook.blocked', { why: info.why ?? '' })}</p>
  if (info.cannot) {
    return (
      <div className="ask-hook-hint">
        <p className="convo-ask-unread">{t('askHook.cannot', { why: cannotText(info.cannot), file: info.file })}</p>
        <Snippet info={info} />
      </div>
    )
  }
  const decline = () => {
    set({ ...info, declined: true })
    void api('POST', `/api/hosts/${hostId}/ask-hook`, { declined: true }).catch(() => {})
  }
  const confirm = confirming && (
    <AskHookConfirm
      hostId={hostId}
      hostName={hostName}
      info={info}
      on
      onDone={(i) => {
        set(i)
        toast(t('askHook.done'))
      }}
      onInfo={set}
      onClose={() => setConfirming(false)}
    />
  )
  if (kind === 'declined') {
    return (
      <div className="ask-hook-hint">
        <button type="button" className="link-btn" onClick={() => setConfirming(true)}>
          {t('askHook.enableLink')}
        </button>
        {confirm}
      </div>
    )
  }
  return (
    <div className="ask-hook-hint">
      <p className="convo-ask-unread">{t('askHook.why')}</p>
      <div className="convo-ask-more">
        <button type="button" className="btn btn-sm" onClick={() => setConfirming(true)}>
          {t('askHook.enable')}
        </button>
        <button type="button" className="btn btn-ghost btn-sm" onClick={decline}>
          {t('askHook.decline')}
        </button>
      </div>
      {confirm}
    </div>
  )
}

// AskHookRow: the host's page — whether it is on, and the switch.
export function AskHookRow({ hostId, hostName }: { hostId: number; hostName: string }) {
  const toast = useToast()
  const { info, failed, set } = useAskHook(hostId, true)
  const [confirming, setConfirming] = useState<boolean | null>(null)
  const [infoOpen, setInfoOpen] = useState(false)
  let state: string
  if (failed) state = t(failed instanceof ApiError && failed.code === 'no_connection' ? 'askHook.state.noConnection' : 'askHook.state.unknown')
  else if (!info) state = t('common.loading')
  else if (info.state === 'blocked') state = t('askHook.state.blocked', { why: info.why ?? '' })
  else if (info.state) state = t(('askHook.state.' + info.state) as I18nKey)
  else state = t('askHook.state.unknown')
  const row = askHookRowState(info)
  const file = info?.file ?? '~/.claude/settings.json'
  const hasDetail = row.hintKey === 'askHook.rowHint'
  return (
    <section className="ask-hook-row" aria-labelledby="ask-hook-title">
      <div className="ask-hook-head">
        <h3 id="ask-hook-title">{t('askHook.row')}</h3>
        {hasDetail && (
          <InfoTipButton
            open={infoOpen}
            onToggle={() => setInfoOpen((v) => !v)}
            panelId="ask-hook-info"
            label={t('askHook.row')}
          />
        )}
      </div>
      <p className="hint">{t(row.hintKey, { file, min: ASK_HOOK_NO_NEED_VERSION })}</p>
      {hasDetail && infoOpen && (
        <p id="ask-hook-info" className="info-tip-body" role="note">
          {t('askHook.rowHintInfo', { file })}
        </p>
      )}
      <p className="ask-hook-state" role="status">
        {state}
        {info?.cannot && <> · {cannotText(info.cannot)}</>}
      </p>
      {row.showSnippet && info && <Snippet info={info} />}
      {(row.canTurnOn || row.canTurnOff) && info && (
        <div>
          <button type="button" className="btn" onClick={() => setConfirming(row.canTurnOn)}>
            {t(row.canTurnOn ? 'askHook.turnOn' : 'askHook.turnOff')}
          </button>
        </div>
      )}
      {confirming !== null && info && (
        <AskHookConfirm
          hostId={hostId}
          hostName={hostName}
          info={info}
          on={confirming}
          onDone={(i) => {
            set(i)
            toast(t(confirming ? 'askHook.done' : 'askHook.offDone'))
          }}
          onInfo={set}
          onClose={() => setConfirming(null)}
        />
      )}
    </section>
  )
}

// BellHookRow: the host's page — Claude Code ringing the terminal's bell
// when it stops (the same file as the question hook, on its own): so a
// page in sight plays a sound for one run in a plain terminal or tmux
// (herdr's agents are told by herdr: terminal/chime.ts).
export function BellHookRow({ hostId, hostName }: { hostId: number; hostName: string }) {
  const toast = useToast()
  const { info, failed, set } = useAskHook(hostId, true)
  const [confirming, setConfirming] = useState<boolean | null>(null)
  const [infoOpen, setInfoOpen] = useState(false)
  const b = info?.bell
  let state: string
  if (failed) state = t(failed instanceof ApiError && failed.code === 'no_connection' ? 'askHook.state.noConnection' : 'askHook.state.unknown')
  else if (!info) state = t('common.loading')
  else if (b?.state === 'blocked') state = t('askHook.state.blocked', { why: b.why ?? '' })
  else if (b?.state) state = t(('askHook.state.' + b.state) as I18nKey)
  else state = t('askHook.state.unknown')
  const canChange = !!info && !info.cannot && (b?.state === 'on' || b?.state === 'off')
  const file = info?.file ?? '~/.claude/settings.json'
  return (
    <section className="ask-hook-row" aria-labelledby="bell-hook-title">
      <div className="ask-hook-head">
        <h3 id="bell-hook-title">{t('bellHook.row')}</h3>
        <InfoTipButton
          open={infoOpen}
          onToggle={() => setInfoOpen((v) => !v)}
          panelId="bell-hook-info"
          label={t('bellHook.row')}
        />
      </div>
      <p className="hint">{t('bellHook.rowHint', { file })}</p>
      {infoOpen && (
        <p id="bell-hook-info" className="info-tip-body" role="note">
          {t('bellHook.rowHintInfo', { file })}
        </p>
      )}
      <p className="ask-hook-state" role="status">
        {state}
        {info?.cannot && <> · {cannotText(info.cannot)}</>}
      </p>
      {info?.cannot && b && <Snippet info={{ ...info, snippet: b.snippet }} />}
      {canChange && (
        <div>
          <button type="button" className="btn" onClick={() => setConfirming(b?.state === 'off')}>
            {t(b?.state === 'off' ? 'askHook.turnOn' : 'askHook.turnOff')}
          </button>
        </div>
      )}
      {confirming !== null && info && (
        <AskHookConfirm
          hostId={hostId}
          hostName={hostName}
          info={info}
          on={confirming}
          hook="bell"
          onDone={(i) => {
            set(i)
            toast(t(confirming ? 'bellHook.done' : 'askHook.offDone'))
          }}
          onInfo={set}
          onClose={() => setConfirming(null)}
        />
      )}
    </section>
  )
}
