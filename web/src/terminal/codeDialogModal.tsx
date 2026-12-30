import { Code2 } from 'lucide-react'
import { api, ApiError, errorText } from '../api'
import { getLang, hasKey, t } from '../i18n'
import { Dialog } from '../components/ui'
import { AppLink } from '../components/AppLink'
import type { CodeJob, CodeStatus } from './CodeDialog'

const REQUEST_TIMEOUT = 15000
const OVERALL_LIMIT = 15 * 60 * 1000

const working = (s: CodeStatus['state']) =>
  s !== 'ready' && s !== 'failed' && s !== 'stopped' && s !== 'cleanup'

function failureText(st: CodeStatus): string {
  const key = 'code.err.' + (st.error ?? '')
  if (st.error && hasKey(key)) return t(key as Parameters<typeof t>[0])
  return st.message ? t('code.failedDetail', { detail: st.message }) : t('code.failed')
}

export function paintWaitingPage(win: Window, name: string) {
  try {
    const d = win.document
    d.title = t('code.waitTitle', { name })
    const dark = window.matchMedia('(prefers-color-scheme: dark)').matches
    d.body.style.cssText = `margin:0;min-height:100vh;display:grid;place-items:center;font:15px/1.5 -apple-system,system-ui,sans-serif;background:${dark ? '#0f1115' : '#fff'};color:${dark ? '#e6e8ec' : '#16181d'}`
    const p = d.createElement('p')
    p.style.cssText = 'max-width:32ch;text-align:center;padding:0 24px'
    p.textContent = t('code.waitBody', { name })
    d.body.replaceChildren(p)
  } catch {
    /* a blank tab is fine too */
  }
}

export async function runCodeStart({
  hostId,
  name,
  win,
  signal,
  isCurrent,
  onClearTask,
  onJob,
  onMarkRunning,
}: {
  hostId: number
  name: string
  win: Window | null
  signal: AbortSignal
  isCurrent: () => boolean
  onClearTask: () => void
  onJob: (job: CodeJob | null) => void
  onMarkRunning: (hostId: number, on: boolean) => void
}) {
  if (win) paintWaitingPage(win, name)
  const opts = { signal, timeoutMs: REQUEST_TIMEOUT }
  const started = Date.now()
  const fail = (failure: string, status: CodeStatus = { state: 'failed' }) => {
    if (!isCurrent()) return
    win?.close()
    onClearTask()
    onJob({ hostId, name, status, failure })
  }
  try {
    let st = await api<CodeStatus>('POST', `/api/hosts/${hostId}/code`, { lang: getLang() }, opts)
    while (isCurrent() && working(st.state)) {
      if (Date.now() - started > OVERALL_LIMIT) return fail(t('code.tooLong'))
      onJob({ hostId, name, status: st })
      await new Promise((r) => setTimeout(r, 800))
      if (!isCurrent()) return
      st = await api<CodeStatus>('GET', `/api/hosts/${hostId}/code`, undefined, opts)
    }
    if (!isCurrent()) return
    if (st.state === 'ready' && st.url) {
      onMarkRunning(hostId, true)
      onClearTask()
      if (win && !win.closed) {
        win.location.href = st.url
        onJob(null)
      } else {
        onJob({ hostId, name, status: st, readyUrl: st.url })
      }
      return
    }
    fail(failureText(st), st)
  } catch (e) {
    if (e instanceof ApiError && e.code === 'aborted') return
    fail(errorText(e))
  }
}

export function CodeProgressDialog({
  job,
  onRetry,
  onClose,
  onOpened,
}: {
  job: CodeJob
  onRetry: () => void
  onClose: () => void
  onOpened: () => void
}) {
  const failed = !!job.failure
  return (
    <Dialog title={t('code.title', { name: job.name })} onClose={onClose} icon={<Code2 size={18} />}>
      {failed ? (
        <p className="err" role="alert">{job.failure}</p>
      ) : job.readyUrl ? (
        <p className="lead" role="status">{t('code.readyOpenHere')}</p>
      ) : (
        <>
          <p className="lead" role="status" aria-live="polite">{t(('code.state.' + job.status.state) as Parameters<typeof t>[0])}</p>
          {(job.status.state === 'downloading' || job.status.state === 'uploading') && <p className="lead">{t('code.firstTime')}</p>}
          <p className="hint">{t('code.waitHint')}</p>
        </>
      )}
      <div className="dialog-actions">
        {failed && (
          <button className="btn" onClick={onRetry}>
            {t('common.retry')}
          </button>
        )}
        {job.readyUrl ? (
          <AppLink className="btn btn-primary" href={job.readyUrl} newTab onClick={onOpened}>
            {t('code.openNow')}
          </AppLink>
        ) : (
          <button className={'btn' + (failed ? ' btn-primary' : '')} onClick={onClose}>
            {failed ? t('common.close') : t('code.stopWaiting')}
          </button>
        )}
      </div>
    </Dialog>
  )
}
